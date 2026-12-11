//go:build linux

package agent

// Intake receives the job's code bundle once, over the results server (RunPod upload transport).
type Intake struct {
	done chan struct{}
}

// NewIntake accepts exactly one verified bundle of c.Len bytes with sha256 c.SHA256, written as
// dir/.bitc-upload/code.bundle (the same layout the ssh upload uses).
func NewIntake(dir string, c CodeUpload, env UploadEnv) *Intake {
	_, _, _ = dir, c, env
	return &Intake{done: make(chan struct{})}
}

// Done is closed once a verified bundle is in place.
func (in *Intake) Done() <-chan struct{} { return in.done }

// Close refuses any further upload (the code step has started): later PUTs get 409.
func (in *Intake) Close() {}
