package page

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"strconv"
	"strings"
	"time"

	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/cdp/jsonv2"
	"github.com/chromedp/cdproto/io"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"

	"github.com/barockok/brojev/internal/cdp"
	"github.com/barockok/brojev/internal/fetched"
)

// FetchOptions say where a fetched response goes and how big it may be.
type FetchOptions struct {
	Dir      string // saved as Dir/<random id>.<ext>
	MaxBytes int64  // larger responses fail and leave nothing behind
}

// FetchResult describes a saved response.
type FetchResult struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	MIME   string `json:"mime"`
	Status int    `json:"status"` // HTTP status; a 404 is a result, not an error (via network its body may be empty)
	URL    string `json:"url"`    // the URL asked for
	Via    string `json:"via"`    // "network" or "page", see Fetch
}

// chunk is the most one IO.read or one in-page read returns. A
// Runtime.evaluate result travels in one WebSocket frame, so the page path
// keeps each base64 chunk well under the connection's read limit.
const chunk = 1 << 20

// Fetch downloads url as the current page would: its cookies, referrer and
// origin apply. The body goes straight to a file, never through eval, whose
// output an agent sees truncated (a batch step keeps 2000 characters).
//
// It first asks the browser with Network.loadNetworkResource for the main
// frame (via "network"): the request is made by the frame's own loader, it
// is not subject to the page's CORS or CSP, and page scripts cannot see or
// tamper with it. Chrome refuses that command in some cases (for instance
// for some frames and schemes, or with an error instead of a status), so
// when it fails without an HTTP status the page itself runs
// fetch(url, {credentials:"include"}) and streams the body back (via
// "page"). That path is subject to CORS like any page script.
func (p *Page) Fetch(ctx context.Context, url string, o FetchOptions) (*FetchResult, error) {
	if err := fetched.CheckURL(url); err != nil {
		return nil, err
	}
	r, err := p.fetchNetwork(ctx, url, o)
	if errors.Is(err, errNetworkRefused) {
		r, perr := p.fetchPage(ctx, url, o)
		if perr != nil {
			// Report both: the first says why Chrome would not load it,
			// the second is often CORS, which only the page path has.
			return nil, fmt.Errorf("fetch: %v; the in-page fetch failed too: %w", err, perr)
		}
		return r, nil
	}
	return r, err
}

var errNetworkRefused = errors.New("loadNetworkResource refused")

func (p *Page) fetchNetwork(ctx context.Context, url string, o FetchOptions) (*FetchResult, error) {
	fs, err := p.frames(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cdproto.Call(ctx, p.S, network.LoadNetworkResource, network.LoadNetworkResourceParams{
		FrameID: fs[0].ID, URL: url,
		Options: &network.LoadNetworkResourceOptions{DisableCache: false, IncludeCredentials: true},
	})
	if err != nil {
		// A protocol error is Chrome refusing the command; a dead
		// connection or a timeout would fail the page path too.
		var ce *cdp.Error
		if errors.As(err, &ce) {
			return nil, fmt.Errorf("%w: %v", errNetworkRefused, err)
		}
		return nil, err
	}
	rs := res.Resource
	if rs == nil || (rs.Stream == "" && rs.HTTPStatusCode == 0) {
		// No answer from the server at all (a net error such as a refused
		// connection, or a request Chrome would not make): the page path
		// gets its own try and its own error message.
		why := "no resource"
		if rs != nil {
			why = rs.NetErrorName
		}
		return nil, fmt.Errorf("%w: %s", errNetworkRefused, why)
	}
	out := &FetchResult{URL: url, Via: "network", Status: int(rs.HTTPStatusCode)}
	length := int64(-1)
	for k, v := range rs.Headers {
		s, _ := v.(string)
		switch strings.ToLower(k) {
		case "content-type":
			out.MIME = mediaType(s)
		case "content-length":
			if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
				length = n
			}
		}
	}
	if rs.Stream != "" {
		// Close the stream on every path so Chrome frees its buffer.
		defer cdproto.Call(context.WithoutCancel(ctx), p.S, io.Close, io.CloseParams{Handle: rs.Stream})
	}
	f, err := fetched.Create(o.Dir, o.MaxBytes)
	if err != nil {
		return nil, err
	}
	defer f.Discard()
	if length > o.MaxBytes {
		// Refuse before reading a byte when the server says how big it is.
		return nil, fetched.TooLarge(o.MaxBytes)
	}
	for rs.Stream != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var rd struct {
			Base64 bool   `json:"base64Encoded"`
			Data   string `json:"data"`
			EOF    bool   `json:"eof"`
		}
		if err := p.S.Call(ctx, io.CommandRead, io.ReadParams{Handle: rs.Stream, Size: chunk}, &rd); err != nil {
			return nil, err
		}
		b := []byte(rd.Data)
		if rd.Base64 {
			if b, err = base64.StdEncoding.DecodeString(rd.Data); err != nil {
				return nil, fmt.Errorf("fetch: IO.read: %w", err)
			}
		}
		if err := f.Write(b); err != nil {
			return nil, err
		}
		if rd.EOF {
			break
		}
	}
	return finish(f, out)
}

// pageFetchJS starts fetch(url) in the page's brojev world and parks the
// body reader in a global map under id, for pageReadJS to drain. The
// isolated world shares the page's origin and cookies but not its globals,
// so a page that replaced window.fetch cannot see or change the request.
const pageFetchJS = `(async (url, id) => {
  const m = globalThis.__brojevFetch || (globalThis.__brojevFetch = new Map());
  const r = await fetch(url, {credentials: "include"});
  m.set(id, {reader: r.body ? r.body.getReader() : null, buf: null, off: 0});
  return {status: r.status, mime: r.headers.get("content-type") || "", length: r.headers.get("content-length") || ""};
})(%s, %s)`

// pageReadJS returns up to max bytes of the body as base64, and eof once
// the body is done.
const pageReadJS = `(async (id, max) => {
  const s = globalThis.__brojevFetch && globalThis.__brojevFetch.get(id);
  if (!s) throw new Error("fetch " + id + ": the reader is gone (did the page navigate?)");
  const parts = [];
  let n = 0, eof = false;
  while (n < max) {
    if (!s.buf || s.off >= s.buf.length) {
      if (!s.reader) { eof = true; break; }
      const {value, done} = await s.reader.read();
      if (done) { eof = true; break; }
      s.buf = value; s.off = 0;
      continue;
    }
    const take = Math.min(max - n, s.buf.length - s.off);
    parts.push(s.buf.subarray(s.off, s.off + take));
    s.off += take; n += take;
  }
  let bin = "";
  for (const p of parts) for (let i = 0; i < p.length; i += 0x8000) bin += String.fromCharCode.apply(null, p.subarray(i, i + 0x8000));
  return {data: btoa(bin), eof};
})(%s, %d)`

// pageDoneJS drops the reader (cancelling an unfinished body).
const pageDoneJS = `(() => {
  const m = globalThis.__brojevFetch, s = m && m.get(%s);
  if (s) { m.delete(%s); if (s.reader) s.reader.cancel().catch(() => {}); }
  return true;
})()`

func (p *Page) fetchPage(ctx context.Context, url string, o FetchOptions) (*FetchResult, error) {
	if err := fetched.CheckURL(url); err != nil {
		return nil, err
	}
	fs, err := p.frames(ctx)
	if err != nil {
		return nil, err
	}
	main := fs[0]
	var rid [8]byte
	rand.Read(rid[:])
	id := jsString(hex.EncodeToString(rid[:]))
	call := func(ctx context.Context, expr string, out any) error {
		cid, err := p.world(ctx, main)
		if err != nil {
			return err
		}
		yes := true
		res, err := cdproto.Call(ctx, main.sess, runtime.Evaluate, runtime.EvaluateParams{Expression: expr, ContextID: cid, ReturnByValue: &yes, AwaitPromise: &yes})
		if err != nil {
			return err
		}
		if res.ExceptionDetails != nil {
			return fmt.Errorf("fetch: %w", jsError(res.ExceptionDetails))
		}
		if res.Result == nil || len(res.Result.Value) == 0 {
			return errors.New("fetch: no result from the page")
		}
		return jsonv2.Unmarshal(res.Result.Value, out)
	}
	var head struct {
		Status int    `json:"status"`
		MIME   string `json:"mime"`
		Length string `json:"length"`
	}
	if err := call(ctx, fmt.Sprintf(pageFetchJS, jsString(url), id), &head); err != nil {
		return nil, err
	}
	defer func() {
		// Also on error: a reader left in the map would keep the body alive.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var ok bool
		_ = call(cctx, fmt.Sprintf(pageDoneJS, id, id), &ok)
	}()
	out := &FetchResult{URL: url, Via: "page", Status: head.Status, MIME: mediaType(head.MIME)}
	f, err := fetched.Create(o.Dir, o.MaxBytes)
	if err != nil {
		return nil, err
	}
	defer f.Discard()
	if n, err := strconv.ParseInt(head.Length, 10, 64); err == nil && n > o.MaxBytes {
		return nil, fetched.TooLarge(o.MaxBytes)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var rd struct {
			Data string `json:"data"`
			EOF  bool   `json:"eof"`
		}
		if err := call(ctx, fmt.Sprintf(pageReadJS, id, chunk), &rd); err != nil {
			return nil, err
		}
		b, err := base64.StdEncoding.DecodeString(rd.Data)
		if err != nil {
			return nil, fmt.Errorf("fetch: page chunk: %w", err)
		}
		if err := f.Write(b); err != nil {
			return nil, err
		}
		if rd.EOF {
			break
		}
	}
	return finish(f, out)
}

func finish(f *fetched.File, out *FetchResult) (*FetchResult, error) {
	path, err := f.Save(fetched.Ext(out.MIME, out.URL))
	if err != nil {
		return nil, err
	}
	out.Path, out.Size, out.SHA256 = path, f.Size(), f.SHA256()
	return out, nil
}

// mediaType is the type of a Content-Type header without its parameters.
func mediaType(ct string) string {
	if mt, _, err := mime.ParseMediaType(ct); err == nil {
		return mt
	}
	return strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
}
