//go:build linux

package transport

import (
	"context"
	"errors"
	"time"
)

const childRollbackLimit = 10 * time.Second

// start publishes the pending record, starts the child and commits its identity. The pending record
// goes only when the child never ran or has been reaped; otherwise it stays and the lab reads Unknown.
func (p processStore) start(ctx context.Context, owner Owner, command childCommand, target Executable) (*child, error) {
	if err := p.reserve(owner, target.identity); err != nil {
		return nil, err
	}
	c, err := startChild(ctx, command)
	if err != nil {
		return nil, errors.Join(err, p.abandon(owner))
	}
	if err := p.commit(c.record(owner, target)); err != nil {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), childRollbackLimit)
		defer cancel()
		return nil, p.rollback(stopCtx, c, owner, err)
	}
	return c, nil
}

func (p processStore) rollback(ctx context.Context, c *child, owner Owner, cause error) error {
	if err := c.stop(ctx); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, p.abandon(owner))
}
