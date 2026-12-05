package browser

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/barockok/brojev/internal/cdp"
)

// The downloads tool returns this list as JSON: no downloads is [], not
// null, both before EnableDownloads ran and after it with nothing saved.
func TestDownloadsEmptyIsArray(t *testing.T) {
	for _, b := range []*Browser{{}, {dl: &downloads{}}} {
		got, err := json.Marshal(b.Downloads())
		if err != nil || string(got) != "[]" {
			t.Fatalf("got %s %v", got, err)
		}
	}
}

func TestNoDefaultContext(t *testing.T) {
	yes := &cdp.Error{Method: "Browser.setDownloadBehavior", Code: -32000, Message: "Browser context management is not supported."}
	if !noDefaultContext(yes) {
		t.Fatal("not recognised")
	}
	for _, err := range []error{errors.New("boom"), &cdp.Error{Code: -32000, Message: "Target closed"}} {
		if noDefaultContext(err) {
			t.Fatalf("%v recognised", err)
		}
	}
}
