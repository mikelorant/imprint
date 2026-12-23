// Package pipeline wires the content compiler stages together with stage-tagged
// errors, deferred environment expansion, timezone resolution and opt-in debug
// dumps.
package pipeline

// Stage names reported in StageError.Stage.
const (
	StageConfig    = "config"
	StageAcquire   = "acquire"
	StageTransform = "transform"
	StageCompose   = "compose"
	StageRender    = "render"
	StageEncode    = "encode"
	StageDeliver   = "deliver"
)

// StageError wraps an error with the name of the pipeline stage that failed.
type StageError struct {
	Stage string
	Err   error
}

func (e *StageError) Error() string { return e.Stage + ": " + e.Err.Error() }

// Unwrap returns the underlying stage error.
func (e *StageError) Unwrap() error { return e.Err }

func stageErr(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &StageError{Stage: stage, Err: err}
}
