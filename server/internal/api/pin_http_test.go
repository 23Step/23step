package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/23Step/23step/cli/pkg/contract"
)

func TestPinHTTPRangeAndReadOnly(t *testing.T) {
	ts := newTestServer(t)
	_, shareID := seedStep(t, ts)
	url := ts.URL + "/s/" + shareID + "/frames/1/annotations"
	high := putAs(t, url, `{"seq":1,"comment":"","strokes":[],"notes":[{"text":"nope","x":1.2,"y":0.2}],"version":0}`, "0", testOwner)
	body := readBody(t, high)
	if high.StatusCode != http.StatusBadRequest || !strings.Contains(body, "out of range") {
		t.Fatalf("range %d %s", high.StatusCode, body)
	}
	res := sessionReq(t, http.MethodPatch, ts.URL+"/s/"+shareID, `{"visibility":"`+contract.VisPublic+`"}`, testOwner)
	res.Body.Close()
	anon := putAs(t, url, `{"seq":1,"comment":"","strokes":[],"notes":[{"text":"nope","x":0.2,"y":0.2}],"version":0}`, "0", "")
	if anon.StatusCode != http.StatusForbidden && anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("public viewer %d", anon.StatusCode)
	}
	anon.Body.Close()
}
