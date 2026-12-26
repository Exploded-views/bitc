package run

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Exploded-views/bitc/internal/exit"
	"github.com/Exploded-views/bitc/internal/proc"
)

// ExecSpec is one command run under a hold (spec 6.4).
type ExecSpec struct {
	Argv          []string
	Env           []string
	Dir           string
	Stdin         *os.File
	Stdout        *os.File
	Stderr        *os.File
	OnSignal      string // "terminate" | "forward-and-wait"
	Grace         time.Duration
	Timeout       time.Duration // > 0: terminate the command this long after it started (spec 6.4)
	MaxSignalWait time.Duration
	// Started records the command's process. The command does not run until it returns: an error
	// ends the run with code 69 and the command never executes.
	Started  func(pid, pgid int, leaderStart uint64) error
	Pending  chan os.Signal // optional: a channel the caller registered; Exec takes it over
	NoHangup bool           // detached supervisor (spec 7): SIGHUP is neither handled nor forwarded
	// OnKill, if set, runs when the command is sent SIGKILL (the grace after a signal or the time
	// limit has run out, or a forward-and-wait run gave up). A container's docker CLI dies without
	// stopping its container: this is where the container is force-removed.
	OnKill func()
}

// ExecResult is how the command ended.
type ExecResult struct {
	Code        int            // the command's code, 128+N if it died of signal N, or 128+N after terminate; 124 after the time limit
	TimedOut    bool           // the time limit ended the command (Code is exit.TimedOut)
	Interrupted syscall.Signal // the signal bitc received, 0 if none
	StartErr    error          // the command could not start (Code 126 or 127), or bitc could not record it (Code 69)
	PeakRSSKB   *int64         // the command's peak resident set in KiB; nil when unknown or the command did not run
}

func isTTY(f *os.File) bool {
	if f == nil {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlGetTermios)
	return err == nil
}

// afterGateStart, beforeRecord, afterWait, onSignal and onForward are test seams. afterGateStart
// runs, with the pid of the started process (the exec gate), as soon as it has started; beforeRecord
// with the same pid before Exec records it (Started); afterWait once that process has been reaped;
// onSignal each time the loop takes a signal off its channel; onForward each time Exec sends a
// catchable signal to the command, with whether the exec had already happened. They are package
// globals read by every Exec, so a test in internal/run that sets them must not use t.Parallel
// (nor run beside one that does).
var (
	afterGateStart func(pid int)
	beforeRecord   func(pid int)
	afterWait      func()
	onSignal       func(sig syscall.Signal)
	onForward      func(sig syscall.Signal, execDone bool)
)

var handled = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// Exec runs the command as bitc's child and returns how it ended (spec 6.4).
//
// The command is started through an exec gate (gate.go): its process exists, in its own group,
// but runs nothing until Started has recorded it. Signals bitc receives before the exec has
// happened are queued and forwarded once it has, so the command sees each of them as without a
// gate; the grace and max_signal_wait clocks start when the signal is received, not when it is
// forwarded. SIGKILL is never held.
func Exec(ctx context.Context, s ExecSpec) (ExecResult, error) {
	tty := isTTY(s.Stdin)
	resolved := exec.Command(s.Argv[0], s.Argv[1:]...) // the PATH lookup stays the parent's

	hs := handled
	if s.NoHangup {
		hs = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT}
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, hs...)
	defer signal.Stop(sigs)
	if s.Pending != nil { // the caller's channel covered the hand-off; ours is registered now
		signal.Stop(s.Pending)
	drain:
		for {
			select {
			case sig := <-s.Pending:
				select { // a full sigs already escalates; never block before the command starts
				case sigs <- sig:
				default:
				}
			default:
				break drain
			}
		}
	}

	startErr := make(chan error, 1)
	done := make(chan error, 1)
	var gt *gate
	var leader proc.Stat // read before Wait can reap the gate; published by the send on startErr
	var leaderErr error
	exit.Go(func() {
		// Pdeathsig belongs to the thread that forked the child: keep this goroutine on its
		// thread until Wait returns, so the child is killed only when bitc itself dies.
		runtime.LockOSThread()
		g, err := startFn(resolved, s, !tty)
		if err == nil {
			gt = g
			if s.Started != nil {
				leader, leaderErr = proc.ReadStat(g.cmd.Process.Pid)
			}
		}
		startErr <- err
		if err != nil {
			runtime.UnlockOSThread()
			return
		}
		err = g.cmd.Wait()
		if afterWait != nil {
			afterWait()
		}
		done <- err
		runtime.UnlockOSThread()
	})
	if err := <-startErr; err != nil {
		var se setupError
		if errors.As(err, &se) {
			return ExecResult{Code: exit.Unavailable, StartErr: se.error}, nil
		}
		return ExecResult{Code: startCode(err), StartErr: err}, nil
	}
	cmd := gt.cmd
	pid := cmd.Process.Pid
	if afterGateStart != nil {
		afterGateStart(pid)
	}
	var hello bool
	select {
	case hello = <-gt.hello:
	case <-ctx.Done(): // as a cancel does later: the gate has not released the command, so it just ends
		_ = cmd.Process.Kill() // the gate, by its exact pid
		_ = gt.release.Close()
		<-done
		return ExecResult{Code: 128 + int(syscall.SIGTERM), Interrupted: syscall.SIGTERM}, nil
	}
	if !hello { // the gate ended before it said hello: the command never ran
		_ = gt.release.Close()
		err := <-done
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return ExecResult{Code: codeOf(err, cmd.ProcessState)}, nil // a signal to the group, as the command would have died
		}
		return ExecResult{Code: exit.Unavailable, StartErr: errors.New("the exec gate did not start")}, nil
	}
	if beforeRecord != nil {
		beforeRecord(pid)
	}
	pgid := pid
	if tty {
		pgid = 0 // the caller's group is not ours: record and signal the command alone
	}
	if s.Started != nil {
		var err error
		if leaderErr != nil {
			err = leaderErr
		} else {
			err = s.Started(pid, pgid, leader.Start)
		}
		if err != nil { // fail closed: the command is not recorded, so it does not run
			_ = cmd.Process.Kill() // the gate, by its exact pid
			_ = gt.release.Close()
			<-done
			return ExecResult{Code: exit.Unavailable, StartErr: errors.New("could not record the command")}, nil
		}
	}
	gt.releaseNow()

	execDone := false // the exec has happened (or failed): forwards go out
	var held []syscall.Signal
	var execErr syscall.Errno
	status := gt.result
	send := func(sig syscall.Signal) {
		if tty {
			_ = syscall.Kill(pid, sig) // leader only: the caller's group is not ours
		} else {
			_ = syscall.Kill(-pgid, sig)
		}
		if onForward != nil && sig != syscall.SIGKILL {
			onForward(sig, execDone)
		}
	}
	forward := func(sig syscall.Signal) {
		if sig == syscall.SIGKILL || execDone {
			if sig == syscall.SIGKILL && s.OnKill != nil {
				s.OnKill()
			}
			send(sig)
			return
		}
		held = append(held, sig) // until the exec: the gate would die of it, the command would not
	}
	var received syscall.Signal
	terminating, timedOut := false, false
	var killAt, giveUpAt, limitAt <-chan time.Time
	if s.Timeout > 0 { // the clock starts with the command, after admission and the record
		limit := time.NewTimer(s.Timeout)
		defer limit.Stop()
		limitAt = limit.C
	}
	ctxDone := ctx.Done() // set to nil once handled: a closed channel would spin the loop
	for {
		select {
		case st := <-status:
			status = nil
			execDone, execErr = true, st.errno
			if execErr != 0 { // the gate is leaving: nothing to forward to
				held = nil
				continue
			}
			for _, sig := range held {
				send(sig)
			}
			held = nil
		case err := <-done:
			if status != nil { // the gate's exit ended the status pipe: the result is ready
				execErr = (<-status).errno
			}
			if execErr != 0 {
				perr := &fs.PathError{Op: "fork/exec", Path: resolved.Path, Err: execErr}
				return ExecResult{Code: startCode(perr), StartErr: perr}, nil
			}
			res := ExecResult{Code: codeOf(err, cmd.ProcessState), Interrupted: received, PeakRSSKB: proc.PeakRSSKiB(cmd.ProcessState)}
			if !tty {
				reapStragglers(pgid, s.Grace)
			}
			if terminating {
				res.Code = 128 + int(received)
			}
			if timedOut {
				res.Code, res.TimedOut, res.Interrupted = exit.TimedOut, true, 0
			}
			return res, nil
		case sig := <-sigs:
			n := sig.(syscall.Signal)
			if onSignal != nil {
				onSignal(n)
			}
			if received == 0 && s.OnSignal == "forward-and-wait" {
				received = n
				forward(n)
				giveUpAt = time.After(s.MaxSignalWait)
				continue
			}
			received, terminating, timedOut = n, true, false // terminate, or a second signal escalates; a signal outranks the limit
			forward(n)
			if killAt == nil { // the SIGKILL is due grace after the first escalation, whatever follows
				killAt = time.After(s.Grace)
			}
		case <-giveUpAt:
			terminating = true
			forward(syscall.SIGKILL)
		case <-killAt:
			forward(syscall.SIGKILL)
		case <-limitAt:
			limitAt = nil
			select { // a command that ended as the limit fired is not a timeout
			case err := <-done:
				done <- err
				continue
			default:
			}
			if !terminating && received == 0 { // a signal that came first keeps its 128+N
				received, terminating, timedOut = syscall.SIGTERM, true, true
				forward(syscall.SIGTERM)
				killAt = time.After(s.Grace)
			}
		case <-ctxDone:
			ctxDone = nil
			if !terminating {
				received, terminating = syscall.SIGTERM, true
				forward(syscall.SIGTERM)
				killAt = time.After(s.Grace)
			}
		}
	}
}

func codeOf(err error, ps *os.ProcessState) int {
	if ps == nil {
		return exit.Unavailable
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return exit.Unavailable
	}
	return ps.ExitCode()
}

// reapStragglers: processes left in the hold's group get SIGTERM, then SIGKILL after grace.
func reapStragglers(pgid int, grace time.Duration) {
	if syscall.Kill(-pgid, 0) != nil {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if syscall.Kill(-pgid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}
