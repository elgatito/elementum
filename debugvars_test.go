package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestDebugVarsHideTheCommandLine(t *testing.T) {
	w := httptest.NewRecorder()
	debugVars(w, nil)
	vars := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &vars); err != nil {
		t.Fatal(err)
	}
	if vars["memstats"] == nil || vars["cmdline"] != nil {
		t.Errorf("memstats %v, cmdline %v", vars["memstats"] != nil, vars["cmdline"])
	}
}
