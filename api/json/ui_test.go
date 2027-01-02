package jsonapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elgatito/elementum/api/json"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/ui"
)

func TestUIEventsAndAnswers(t *testing.T) {
	setCreds(t, "user", "secret")
	r := newEngine()
	cid := fmt.Sprintf("tv%d", time.Now().UnixNano()) // ui.Default outlives the test
	get := func(path string) *httptest.ResponseRecorder {
		return do(r, request{path: path, user: "user", pass: "secret"})
	}

	if w := do(r, request{path: "/api/ui/events?client_id=" + cid}); w.Code != http.StatusUnauthorized {
		t.Errorf("no auth: %d", w.Code)
	}
	for _, q := range []string{"", "client_id=bad%20id", "client_id=" + cid + "&wait=61", "client_id=" + cid + "&since=-1", "client_id=" + cid + "&lang=deutsch"} {
		if w := get("/api/ui/events?" + q); w.Code != http.StatusBadRequest || errorCode(t, w) != jsonapi.ErrorCodeBadRequest {
			t.Errorf("%q: %d %s", q, w.Code, w.Body)
		}
	}
	w204 := get("/api/ui/events?client_id=" + cid + "&wait=0")
	if w204.Code != http.StatusNoContent || w204.Header().Get("X-UI-Epoch") == "" {
		t.Fatalf("idle poll: %d epoch %q", w204.Code, w204.Header().Get("X-UI-Epoch"))
	}

	// A toast and a question reach the poll; the first answer wins, the second gets 410.
	ui.Default.Notify(ui.Notice{Title: "Elementum", Message: "hello"})
	done := make(chan bool)
	go func() {
		yes, ok := ui.HTTPHost{B: ui.Default}.Confirm(context.Background(), ui.Question{Title: "t", Message: "m", Timeout: 5 * time.Second})
		done <- yes && ok
	}()
	var batch jsonapi.UIEventBatch
	var q jsonapi.UIEvent
	for q.Id == "" {
		w := get("/api/ui/events?client_id=" + cid + "&wait=2")
		if w.Code != http.StatusOK {
			t.Fatalf("poll: %d %s", w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &batch); err != nil {
			t.Fatal(err)
		}
		if batch.Epoch == "" || batch.Epoch != w.Header().Get("X-UI-Epoch") {
			t.Errorf("epoch %q vs header %q", batch.Epoch, w.Header().Get("X-UI-Epoch"))
		}
		for _, e := range batch.Events {
			if e.Kind == jsonapi.UIEventKindConfirm {
				q = e
			}
		}
	}
	answer := func(id, client string) *httptest.ResponseRecorder {
		return do(r, request{method: http.MethodPost, path: "/api/ui/requests/" + id, body: `{"client_id":"` + client + `","yes":true}`, user: "user", pass: "secret"})
	}
	if w := answer(q.Id, "bad id"); w.Code != http.StatusBadRequest {
		t.Errorf("bad client id: %d", w.Code)
	}
	if w := answer("00000000000000000000000000000000", "tv"); w.Code != http.StatusNotFound {
		t.Errorf("unknown: %d", w.Code)
	}
	if w := answer(q.Id, "tv"); w.Code != http.StatusNoContent {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	if w := answer(q.Id, "other-tv"); w.Code != http.StatusGone || errorCode(t, w) != jsonapi.ErrorCodeUiRequestExpired {
		t.Errorf("second answer: %d %s", w.Code, w.Body)
	}
	if !<-done {
		t.Error("the question did not get the yes")
	}
}

// The language chosen in one app reaches the others: at their start and with their polls.
func TestAppLanguage(t *testing.T) {
	setCreds(t, "", "")
	r := newEngine()
	t.Cleanup(func() { database.GetStormDB().Delete("Apps", "language") })
	read := func() (string, string) {
		var info jsonapi.SystemInfo
		if err := json.Unmarshal(do(r, request{path: "/api/system/info"}).Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		got := ""
		if info.AppLanguage != nil {
			got = *info.AppLanguage
		}
		return got, do(r, request{path: "/webui/ui/events?client_id=lang-tab&wait=0"}).Header().Get("X-UI-Language")
	}
	if info, header := read(); info != "" || header != "" {
		t.Fatalf("chosen before the choice: %q %q", info, header)
	}
	for _, tc := range []struct {
		lang, want string
		code       int
	}{{"de-DE", "de-DE", 204}, {"deutsch", "de-DE", 400}, {"", "de-DE", 400}, {"auto", "auto", 204}} {
		w := do(r, request{method: http.MethodPut, path: "/api/system/language", body: `{"language":"` + tc.lang + `"}`})
		if info, header := read(); w.Code != tc.code || info != tc.want || header != tc.want {
			t.Errorf("%q: %d, info %q, header %q", tc.lang, w.Code, info, header)
		}
	}
}

// The theme chosen in one app reaches the others: at their start and with their polls.
func TestAppTheme(t *testing.T) {
	setCreds(t, "", "")
	r := newEngine()
	t.Cleanup(func() { database.GetStormDB().Delete("Apps", "theme") })
	read := func() (string, string) {
		var info jsonapi.SystemInfo
		if err := json.Unmarshal(do(r, request{path: "/api/system/info"}).Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		got := ""
		if info.AppTheme != nil {
			got = string(*info.AppTheme)
		}
		return got, do(r, request{path: "/webui/ui/events?client_id=theme-tab&wait=0"}).Header().Get("X-UI-Theme")
	}
	if info, header := read(); info != "" || header != "" {
		t.Fatalf("chosen before the choice: %q %q", info, header)
	}
	for _, tc := range []struct {
		theme, want string
		code        int
	}{{"light", "light", 204}, {"pink", "light", 400}, {"", "light", 400}, {"dark", "dark", 204}, {"auto", "auto", 204}} {
		w := do(r, request{method: http.MethodPut, path: "/api/system/theme", body: `{"theme":"` + tc.theme + `"}`})
		if info, header := read(); w.Code != tc.code || info != tc.want || header != tc.want {
			t.Errorf("%q: %d, info %q, header %q", tc.theme, w.Code, info, header)
		}
	}
}
