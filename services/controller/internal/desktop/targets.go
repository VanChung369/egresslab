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

	// helper reports whether a helper answers on a running target; nil asks none.
	helper     func(ctx context.Context, kind, name string) bool
	helperWait time.Duration
}

func machineTargets() runtimeTargets {
	return runtimeTargets{kind: labruntime.DefaultKind, list: labruntime.ListTargets, wait: 5 * time.Second,
		helper: helperAnswers, helperWait: 3 * time.Second}
}

// helperAnswers reads the helper's identity on the target, as a trust's first step does. A target
// without a helper cannot be trusted.
func helperAnswers(ctx context.Context, kind, name string) bool {
	// An empty WSL name would run in the default distribution, starting it.
	if name == "" {
		return false
	}

	provider, err := labruntime.New(kind, labruntime.Options{WSLDistro: name, LimaInstance: name})
	if err != nil || provider.Kind() != kind || provider.Target() != name {
		return false
	}

	_, err = provider.Transport().HelperInfo(ctx)

	return err == nil
}

type TargetsView struct {
	Provider  string              `json:"provider,omitempty"`
	Items     []labruntime.Target `json:"items"`
	ErrorCode string              `json:"error_code,omitempty"`
}

func (t runtimeTargets) view(parent context.Context) TargetsView {
	kind, err := t.kind()
	if err != nil {
		return TargetsView{Items: []labruntime.Target{}, ErrorCode: CodeTargetsUnavailable}
	}

	ctx, cancel := context.WithTimeout(parent, t.wait)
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

	if t.helper != nil {
		t.askHelpers(parent, kind, got.items)
	}

	return TargetsView{Provider: kind, Items: got.items}
}

// askHelpers asks each running target's helper at once, bounded by helperWait: one that has not
// answered by then reads as having none. A stopped target is not asked, which would start it, and no
// helper runs in it.
func (t runtimeTargets) askHelpers(parent context.Context, kind string, items []labruntime.Target) {
	ctx, cancel := context.WithTimeout(parent, t.helperWait)
	defer cancel()

	type answer struct {
		index int
		ok    bool
	}

	answers := make(chan answer, len(items))
	asked := 0

	for i, item := range items {
		items[i].Helper = false

		if !item.Running {
			continue
		}

		asked++

		go func() { answers <- answer{i, t.helper(ctx, kind, item.Name)} }()
	}

	for ; asked > 0; asked-- {
		select {
		case a := <-answers:
			items[a.index].Helper = a.ok
		case <-ctx.Done():
			return
		}
	}
}
