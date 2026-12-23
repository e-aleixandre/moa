package mcp

import (
	"context"
	"errors"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// startupCommandTransport keeps the SDK's graceful shutdown for ready servers.
// During initialization and discovery, however, the SDK can wait for an
// unresponsive process in Close before it returns control to the manager.
type startupCommandTransport struct {
	sdkmcp.CommandTransport
	stopAbort func() bool
	aborted   chan struct{}
}

func (t *startupCommandTransport) Connect(ctx context.Context) (sdkmcp.Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := t.CommandTransport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	// Start has populated Command.Process. If cancellation already happened,
	// AfterFunc still runs and the SDK can reap the process in its Close.
	t.aborted = make(chan struct{})
	t.stopAbort = context.AfterFunc(ctx, func() {
		if procGroupSupported {
			killProcGroup(t.Command)
		} else {
			_ = t.Command.Process.Kill()
		}
		close(t.aborted)
	})
	return conn, nil
}

func (t *startupCommandTransport) finish() {
	if t.stopAbort != nil && !t.stopAbort() {
		<-t.aborted
	}
}

// A killed subprocess can report EOF before the SDK reports the cancellation.
// Preserve cancellation for callers that distinguish it from a server failure.
func startupError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		if err == nil {
			return ctxErr
		}
		return errors.Join(err, ctxErr)
	}
	return err
}
