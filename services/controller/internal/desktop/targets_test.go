package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

func testTargets() runtimeTargets {
	return runtimeTargets{
		kind: func() (string, error) { return "lima", nil },
		list: func(context.Context, string) ([]labruntime.Target, error) {
			return []labruntime.Target{{Name: "egresslab", Running: true}}, nil
		},
		wait: time.Second,
	}
}

func TestRuntimeTargetsRoute(t *testing.T) {
	gate := &sync.Mutex{}
	m := NewManager(t.TempDir(), &fakeEngine{}, gate, time.Now, nil)
	t.Cleanup(m.Wait)
	h := newHandler(m, newRuntimeObserver(t.TempDir(), gate, time.Now), testEndpointAccess(t), testTargets(),
		nil, http.NotFoundHandler())

	rec := serve(t, h, http.MethodGet, "/runtime-targets", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{"provider": "lima", "items": []any{map[string]any{"name": "egresslab", "running": true, "helper": false}}}
	if !reflect.DeepEqual(view, want) {
		t.Fatalf("%s", rec.Body)
	}
}

func TestRuntimeTargetsView(t *testing.T) {
	failed := errors.New("failed")
	none := []labruntime.Target{}

	for name, tc := range map[string]struct {
		kind func() (string, error)
		list func(context.Context, string) ([]labruntime.Target, error)
		want TargetsView
	}{
		"no runtime for the platform": {
			kind: func() (string, error) { return "", failed },
			want: TargetsView{Items: none, ErrorCode: CodeTargetsUnavailable},
		},
		"the list fails": {
			list: func(context.Context, string) ([]labruntime.Target, error) { return nil, failed },
			want: TargetsView{Provider: "wsl", Items: none, ErrorCode: CodeTargetsUnavailable},
		},
		"the list outlives its wait": {
			list: func(context.Context, string) ([]labruntime.Target, error) {
				time.Sleep(time.Second)
				return []labruntime.Target{{Name: "late"}}, nil
			},
			want: TargetsView{Provider: "wsl", Items: none, ErrorCode: CodeTargetsUnavailable},
		},
		"a nil list": {
			list: func(context.Context, string) ([]labruntime.Target, error) { return nil, nil },
			want: TargetsView{Provider: "wsl", Items: none, ErrorCode: CodeTargetsUnavailable},
		},
		"nothing installed": {
			list: func(context.Context, string) ([]labruntime.Target, error) { return []labruntime.Target{}, nil },
			want: TargetsView{Provider: "wsl", Items: none},
		},
	} {
		t.Run(name, func(t *testing.T) {
			targets := runtimeTargets{kind: tc.kind, list: tc.list, wait: 20 * time.Millisecond}
			if targets.kind == nil {
				targets.kind = func() (string, error) { return "wsl", nil }
			}

			start := time.Now()
			if got := targets.view(context.Background()); !reflect.DeepEqual(got, tc.want) || time.Since(start) > 500*time.Millisecond {
				t.Fatalf("%+v after %v", got, time.Since(start))
			}
		})
	}
}

// Only a running target's helper is asked, all at once; one that has not answered within the wait
// reads as having none, and the list still answers.
func TestRuntimeTargetsAskTheRunningHelpers(t *testing.T) {
	var mu sync.Mutex
	asked := []string{}
	slowDone := make(chan struct{})

	targets := runtimeTargets{
		kind: func() (string, error) { return "wsl", nil },
		list: func(context.Context, string) ([]labruntime.Target, error) {
			return []labruntime.Target{{Name: "Ubuntu", Running: true}, {Name: "kernel-test", Running: true},
				{Name: "slow", Running: true}, {Name: "stopped"}}, nil
		},
		wait: time.Second,
		helper: func(ctx context.Context, kind, name string) bool {
			mu.Lock()
			asked = append(asked, kind+"/"+name)
			mu.Unlock()

			if name == "slow" {
				<-ctx.Done()
				time.Sleep(50 * time.Millisecond)
				close(slowDone)

				return true
			}

			return name == "Ubuntu"
		},
		helperWait: 300 * time.Millisecond,
	}

	start := time.Now()
	got := targets.view(context.Background())

	want := TargetsView{Provider: "wsl", Items: []labruntime.Target{{Name: "Ubuntu", Running: true, Helper: true},
		{Name: "kernel-test", Running: true}, {Name: "slow", Running: true}, {Name: "stopped"}}}
	if !reflect.DeepEqual(got, want) || time.Since(start) > time.Second {
		t.Fatalf("%+v after %v", got, time.Since(start))
	}

	// Its late answer must not reach the view, which the race detector would see.
	select {
	case <-slowDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow helper never returned")
	}

	mu.Lock()
	defer mu.Unlock()

	slices.Sort(asked)
	if !slices.Equal(asked, []string{"wsl/Ubuntu", "wsl/kernel-test", "wsl/slow"}) {
		t.Fatalf("asked %v", asked)
	}
}
