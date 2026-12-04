package desktop

import (
	"context"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

const CodeTargetsUnavailable = "RUNTIME_TARGETS_UNAVAILABLE"

type runtimeTargets struct {
	kind func() (string, error)
	list func(ctx context.Context, kind string) ([]labruntime.Target, error)
	wait time.Duration
}

func machineTargets() runtimeTargets {
	return runtimeTargets{kind: labruntime.DefaultKind, list: labruntime.ListTargets, wait: 5 * time.Second}
}

type TargetsView struct {
	Provider  string              `json:"provider,omitempty"`
	Items     []labruntime.Target `json:"items"`
	ErrorCode string              `json:"error_code,omitempty"`
}

func (t runtimeTargets) view(ctx context.Context) TargetsView {
	kind, err := t.kind()
	if err != nil {
		return TargetsView{Items: []labruntime.Target{}, ErrorCode: CodeTargetsUnavailable}
	}

	ctx, cancel := context.WithTimeout(ctx, t.wait)
	defer cancel()

	type listed struct {
		items []labruntime.Target
		err   error
	}

	done := make(chan listed, 1)

	go func() {
		items, err := t.list(ctx, kind)
		done <- listed{items, err}
	}()

	var got listed

	select {
	case got = <-done:
	case <-ctx.Done():
		got.err = ctx.Err()
	}

	if got.err != nil || got.items == nil {
		return TargetsView{Provider: kind, Items: []labruntime.Target{}, ErrorCode: CodeTargetsUnavailable}
	}

	return TargetsView{Provider: kind, Items: got.items}
}
