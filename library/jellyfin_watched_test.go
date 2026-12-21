package library

import (
	"errors"
	"testing"

	"github.com/elgatito/elementum/jellyfin"
)

func TestReconcile(t *testing.T) {
	ref := jellyfin.Ref{Movie: true, ID: 1}
	fail := errors.New("down")
	tests := []struct {
		name                  string
		jf                    bool
		prev                  *bool // nil: first sight
		local                 bool
		unknown               bool // local "not watched" is only missing state
		failing               bool
		wantLocal, wantJF     *bool // what gets set, nil: nothing
		wantState, wantStored bool
	}{
		{name: "played in Jellyfin", jf: true, prev: b(false), local: false, wantLocal: b(true), wantState: true, wantStored: true},
		{name: "unplayed in Jellyfin", jf: false, prev: b(true), local: true, wantLocal: b(false), wantStored: true},
		{name: "changed but local already agrees", jf: true, prev: b(false), local: true, wantState: true, wantStored: true},
		{name: "first sight played in Jellyfin", jf: true, local: false, wantLocal: b(true), wantState: true, wantStored: true},
		{name: "first sight watched locally", jf: false, local: true, wantJF: b(true), wantState: true, wantStored: true},
		{name: "first sight agree", jf: false, local: false, wantStored: true},
		{name: "watched locally later", jf: false, prev: b(false), local: true, wantJF: b(true), wantState: true, wantStored: true},
		{name: "unwatched locally later", jf: true, prev: b(true), local: false, wantJF: b(false), wantStored: true},
		{name: "local state missing keeps Jellyfin played", jf: true, prev: b(true), unknown: true, wantState: true, wantStored: true},
		{name: "local state missing, first sight", jf: true, unknown: true, wantLocal: b(true), wantState: true, wantStored: true},
		{name: "failure keeps old state", jf: true, prev: b(false), local: false, failing: true, wantLocal: b(true), wantStored: true},
		{name: "failure on first sight stores nothing", jf: true, local: false, failing: true, wantLocal: b(true)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotLocal, gotJF *bool
			var err error
			if tt.failing {
				err = fail
			}
			ops := watchedOps{
				local:    func(jellyfin.Ref) (bool, bool) { return tt.local, tt.local || !tt.unknown },
				setLocal: func(_ jellyfin.Ref, w bool) error { gotLocal = &w; return err },
				setJF:    func(_ string, p bool) error { gotJF = &p; return err },
			}
			prev := map[string]bool{}
			if tt.prev != nil {
				prev[ref.Key()] = *tt.prev
			}
			next, _ := reconcile(map[string]jellyfin.Played{ref.Key(): {Ref: ref, ID: "x", Played: tt.jf}}, prev, ops)
			if !eq(gotLocal, tt.wantLocal) || !eq(gotJF, tt.wantJF) {
				t.Errorf("setLocal %v setJF %v, want %v %v", gotLocal, gotJF, tt.wantLocal, tt.wantJF)
			}
			v, stored := next[ref.Key()]
			if stored != tt.wantStored || (stored && v != tt.wantState && !tt.failing) {
				t.Errorf("stored %v=%v, want %v=%v", stored, v, tt.wantStored, tt.wantState)
			}
			if tt.failing && tt.prev != nil && v != *tt.prev {
				t.Errorf("failure changed state to %v", v)
			}
		})
	}
	// Items gone from Jellyfin drop out of the state.
	next, _ := reconcile(nil, map[string]bool{"movie/9": true}, watchedOps{})
	if len(next) != 0 {
		t.Errorf("kept %v", next)
	}
}

func b(v bool) *bool { return &v }

func eq(a, c *bool) bool { return a == nil && c == nil || a != nil && c != nil && *a == *c }
