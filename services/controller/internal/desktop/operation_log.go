package desktop

import "log"

// logOperationFailure logs only the operation's own fields: an engine's error text may carry an
// imported config or a credential.
func logOperationFailure(op Operation) {
	log.Printf("desktop operation id=%s kind=%s status=%s step=%s code=%s", op.ID, op.Kind, op.Status, op.Step, op.ErrorCode)
}
