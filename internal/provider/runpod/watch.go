package runpod

import (
	"bufio"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/provider"
)

// postBeginGrace is how long past min(BEGIN + timeout, D) the host waits for the agent's own kill
// and its EXIT marker before it gives up on a begun job (spec 8.4 step 3, 8.7).
const postBeginGrace = 2 * time.Minute

// The rhythm of Watch. The API counts the log and status reads against the account's quota, so
// they are far apart; the results server is the pod itself behind the proxy and does not count.
const (
	statePoll             = 5 * time.Second  // state.json: how soon BEGIN and the end are seen
	bootLogGap            = 10 * time.Second // log reads before BEGIN (log_interval if shorter)
	defaultLogInterval    = 30 * time.Second // log_interval: log reads after BEGIN
	defaultStatusInterval = 60 * time.Second // status_interval
)

func (p *Provider) watchNow() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// watchWait returns after d, or when ctx ends.
func (p *Provider) watchWait(ctx context.Context, d time.Duration) {
	if p.wait != nil {
		p.wait(ctx, d)
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Watch follows the pod through its results server's state, the container log and the pod's status
// (spec 8.7). Markers count only with this job's nonce.
func (p *Provider) Watch(ctx context.Context, h provider.Handle, out provider.Sink) (provider.Result, error) {
	j := jobOf(h.ID)
	if j == nil {
		return provider.Result{}, fmt.Errorf("pod %s was not launched by this process", h.ID)
	}
	nonce := hex.EncodeToString(j.Nonce[:])
	seen := map[string]int{}
	began, boots := false, 0
	var maxSeq int64
	sawBegin := false // BEGIN came from the log stream
	logEvery := cmp.Or(p.set.LogInterval, defaultLogInterval)
	statusEvery := cmp.Or(p.set.StatusInterval, defaultStatusInterval)
	now := p.watchNow
	until := func(t time.Time) time.Duration { return t.Sub(now()) }
	nextStatus, nextState := now(), now()
	var beganAt time.Time // when the host first saw BEGIN
	startedAt := ""       // the pod's startedAt at the first status read that had one
	var nextTail, nextLog, throttledUntil time.Time
	var logBackoff time.Duration // the last 429 wait (unscaled); 0 after a good read
	readAhead := false           // the state's word has brought a log read forward
	dbg := debugWatch()
	offs := map[provider.Stream]int64{}
	// startCode takes the upload transport's bundle, once: the agent waits for it. It is called at the
	// BOOT marker and at the first verified state read, whichever comes first (the agent writes
	// state.json right after BOOT, and the log stream is lossy); the bundle is taken out of the map, so a second call finds
	// nothing. The loop's last step sends it, and it is removed once sent and on every way out of here.
	var code *sending
	defer func() {
		if code != nil {
			code.up.close()
		}
	}()
	startCode := func() {
		if up := takeUpload(h.ID); up != nil {
			code = p.newSending(up, now(), j.Deadline.Add(-j.Timeout))
		}
	}
	// tail copies what the results server has past the forwarded offsets into the sink (spec 8.7:
	// after BEGIN the command's output comes from out.log and err.log by Range, about every 2s).
	tail := func() {
		for _, st := range []provider.Stream{provider.Stdout, provider.Stderr} {
			w := &tailWriter{out: out, s: st, off: offs}
			_ = p.Output(ctx, h, st, offs[st], w) // a failed or empty read is retried on the next tick
		}
	}
	begin := func() {
		began = true
		beganAt = now()
		nextTail = now().Add(p.scaled(2 * time.Second))
		out.Phase(provider.Begun, "")
		if startedAt == "" {
			nextStatus = now() // a restart is told from the first startedAt: read one now
		}
	}
	// take delivers the lines not seen before; done means that they show how Watch ends.
	take := func(lines []logLine) (res provider.Result, done bool, err error) {
		for _, l := range lines {
			key := l.ts + " " + l.line
			if seen[key] > 0 {
				continue
			}
			seen[key]++
			m, ok := agent.ParseMarker(l.line, nonce)
			switch {
			case !ok:
				if !began {
					out.Setup(l.line)
				}
			case m.Kind == agent.MarkBoot:
				boots++
				if began && boots > 1 {
					return provider.Result{Began: true}, true, fmt.Errorf("pod %s restarted while the command ran", h.ID)
				}
				// upload transport: the agent waits for the bundle, so it goes in this round, before BEGIN
				startCode()
			case m.Kind == agent.MarkSetupFailed:
				// the agent's class decides 69 (repo) or 75 (infra, missing or unparsable: m.Class
				// is "" then); the host tears the pod down either way (spec 8.2, 8.4, 15.9)
				return provider.Result{}, true, &provider.ErrSetup{Step: m.Arg, Class: m.Class, Line: m.Line}
			case m.Kind == agent.MarkLost:
				if began {
					return provider.Result{Began: true}, true, fmt.Errorf("pod %s restarted while the command ran", h.ID)
				}
				return provider.Result{}, true, fmt.Errorf("pod %s restarted before the command started", h.ID)
			case m.Kind == agent.MarkBegin:
				sawBegin = true
				if !began {
					begin()
				}
			case m.Kind == agent.MarkExit:
				exit, _ := strconv.Atoi(m.Arg) // ParseMarker validated it
				if began {
					tail() // the logs are complete once the agent printed EXIT: forward the rest
				}
				return provider.Result{Exit: exit, Began: true}, true, nil
			}
		}
		return provider.Result{}, false, nil
	}
	// readLog makes one log read of at most slice. Log reads are tail=5000 slices (the since= query
	// returned nothing on the live API, 2026-10-23; take drops what was already seen). The next one
	// is due log_interval after this one began (bootLogGap before BEGIN), and not before a 429's
	// wait is over.
	readLog := func(slice time.Duration) (provider.Result, bool, error) {
		from, wall := now(), time.Now()
		lines, status, err := p.logSlice(ctx, h.ID, slice)
		if dbg {
			p.traceSlice(status, lines, wall, err)
		}
		var le *logErr
		switch {
		case err == nil:
			logBackoff = 0
		case errors.As(err, &le) && le.status == 429:
			switch {
			case le.retryAfter > 0:
				logBackoff = min(le.retryAfter, 2*time.Minute)
			case logBackoff == 0:
				logBackoff = 2 * time.Second
			default:
				logBackoff = min(2*logBackoff, 30*time.Second)
			}
			throttledUntil = now().Add(p.scaled(logBackoff))
			if dbg {
				fmt.Fprintf(debugOut, "watch: log read throttled (429), no read for %s\n", logBackoff)
			}
		}
		res, done, terr := take(lines)
		gap := logEvery
		if !began {
			gap = min(bootLogGap, logEvery)
		}
		nextLog = from.Add(p.scaled(gap))
		if throttledUntil.After(nextLog) {
			nextLog = throttledUntil
		}
		return res, done, terr
	}
	// catchUp reads the log out of turn, unless a 429 is still being waited out: before BEGIN the
	// log alone has what the setup printed and the class of a setup failure.
	catchUp := func() (provider.Result, bool, error) {
		if now().Before(throttledUntil) {
			return provider.Result{}, false, nil
		}
		return readLog(p.scaled(2 * time.Second))
	}
	for {
		if ctx.Err() != nil {
			return provider.Result{Began: began}, ctx.Err()
		}
		// start timeout: no BEGIN by create + start_timeout (= D - timeout). The pod exists, so the
		// host tears it down and exits 75, never a fallback (spec 8.2).
		if startBy := j.Deadline.Add(-j.Timeout); !began && now().After(startBy) {
			if res, done, err := catchUp(); done {
				return res, err
			}
			if !began {
				if code != nil {
					return provider.Result{}, fmt.Errorf("pod %s: code upload failed: %w", h.ID, code.late())
				}
				return provider.Result{}, fmt.Errorf("pod %s did not start the command within %d min", h.ID, int(startBy.Sub(j.Created).Minutes()))
			}
		}
		// the agent kills the command at min(BEGIN + timeout, D); the host waits a grace for that
		// kill and the EXIT marker, counting from when it saw BEGIN (spec 8.4 step 3)
		if began && now().After(minTime(beganAt.Add(j.Timeout), j.Deadline).Add(p.scaled(postBeginGrace))) {
			return provider.Result{Began: true}, fmt.Errorf("pod %s timed out after %d min", h.ID, int(j.Timeout.Minutes()))
		}
		// A log read lasts as long as the endpoint keeps it open, at most 60s and never past what is
		// due next; the state, status, tail and start/deadline checks run on their own clocks.
		if !now().Before(nextLog) {
			slice := min(p.scaled(60*time.Second), max(until(minTime(nextStatus, nextState)), p.scaled(time.Second)))
			if began {
				slice = min(slice, p.scaled(2*time.Second))
			}
			if code != nil { // the next try is due before the slice would end
				slice = min(slice, max(until(code.next), p.scaled(time.Second)))
			}
			if res, done, err := readLog(slice); done {
				return res, err
			}
		} else {
			wake := minTime(nextLog, minTime(nextStatus, nextState))
			if code != nil {
				wake = minTime(wake, code.next)
			}
			if began {
				wake = minTime(wake, nextTail)
			}
			p.watchWait(ctx, min(max(until(wake), time.Millisecond), p.scaled(time.Second)))
		}
		if began && !now().Before(nextTail) {
			tail()
			nextTail = now().Add(p.scaled(2 * time.Second))
		}
		// The results server's state.json counts only when its MAC, job and attempt verify. It is
		// how BEGIN and the end are seen soon. The exit it carries is a hint; the job's outcome is
		// decided by the verified result.json (orchestrate complete).
		if !now().Before(nextState) {
			nextState = now().Add(p.scaled(statePoll))
			if st, ok := p.verifiedState(ctx, h, j, &maxSeq, dbg); ok {
				// a verified state proves the server is up and the MAC is right: the bundle goes now
				// when the log stream has not shown BOOT (a no-op once it has been sent)
				startCode()
				ran := st.Phase == "begun" || st.Phase == "ended"
				if !began && !readAhead && (ran || st.Phase == "setup-failed") {
					readAhead = true
					if res, done, err := catchUp(); done {
						return res, err
					}
				}
				if !began && ran {
					begin()
				}
				if began && st.Phase == "ended" && st.Exit != nil {
					why := "stream-missed-end"
					if !sawBegin {
						why = "stream-missed-begin"
					}
					tail()
					return provider.Result{Exit: *st.Exit, Began: true, Why: why}, nil
				}
			}
		}
		if !now().Before(nextStatus) {
			nextStatus = now().Add(p.scaled(statusEvery))
			st, sa, err := p.statusStart(ctx, h.ID)
			// a new start of the pod is a restart even when the container never printed a second
			// BOOT (build mode: the stub's fetch fails once the host deleted the agent ref)
			restarted := false
			if err == nil && sa != "" {
				if startedAt == "" {
					startedAt = sa
				} else {
					restarted = sa != startedAt
				}
			}
			stopped := err == nil && (st == "gone" || st == "EXITED" || st == "TERMINATED" || st == "ERROR")
			if !began && (restarted || stopped) { // a last read of what the pod printed
				if res, done, err := catchUp(); done {
					return res, err
				}
			}
			switch {
			case restarted && began:
				return provider.Result{Began: true}, fmt.Errorf("pod %s restarted while the command ran", h.ID)
			case restarted:
				return provider.Result{}, fmt.Errorf("pod %s restarted before the command started", h.ID)
			case stopped && began:
				return provider.Result{Began: true}, fmt.Errorf("pod %s was lost (%s)", h.ID, st)
			case stopped:
				return provider.Result{}, fmt.Errorf("pod %s stopped before the command started (%s)", h.ID, st)
			}
		}
		if began && code != nil { // the pod has it: only its answer was lost
			code.up.close()
			code = nil
		}
		if code != nil && !now().Before(code.next) {
			first := code.last == ""
			done, err := p.tryCode(ctx, h, code, hex.EncodeToString(j.Bearer[:]))
			switch {
			case err != nil && ctx.Err() != nil:
				return provider.Result{Began: began}, ctx.Err()
			case err != nil:
				return provider.Result{}, fmt.Errorf("pod %s: code upload failed: %w", h.ID, err)
			case done:
				if code.full {
					out.Setup(fmt.Sprintf("code upload: HTTP 409 at try %d, the pod has a bundle already or takes none any more", code.tries))
				} else if code.tries > 1 {
					out.Setup(fmt.Sprintf("code upload: taken after %d tries, %.0f s", code.tries, now().Sub(code.from).Seconds()))
				}
				code.up.close()
				code = nil
			case first:
				out.Setup(fmt.Sprintf("code upload: %s, trying again until %s", code.last, code.until.UTC().Format("15:04:05Z")))
			}
		}
	}
}

type logLine struct{ ts, line string }

// logErr is a non-2xx answer from the log endpoint; retryAfter is its Retry-After (0 when absent).
type logErr struct {
	status     int
	retryAfter time.Duration
}

func (e *logErr) Error() string { return fmt.Sprintf("logs: HTTP %d", e.status) }

// retryAfter parses a Retry-After header given in seconds or as an HTTP date; 0 when absent or bad.
func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// logSlice reads one SSE connection of at most d from tail=5000 and returns its lines and the HTTP
// status (0 when none came).
func (p *Provider) logSlice(ctx context.Context, id string, d time.Duration) ([]logLine, int, error) {
	status := 0
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	req, err := p.api.newReq(ctx, "GET", "/v2/pods/"+id+"/logs?source=container&tail=5000")
	if err != nil {
		return nil, status, err
	}
	resp, err := p.api.http.Do(req)
	if err != nil {
		return nil, status, err
	}
	status = resp.StatusCode
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, status, &logErr{status: status, retryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	}
	var out []logLine
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var ev struct{ TS, Line string }
		if json.Unmarshal([]byte(strings.TrimSpace(data)), &ev) != nil {
			continue
		}
		out = append(out, logLine{ts: ev.TS, line: ev.Line})
		if strings.HasPrefix(ev.Line, agent.MarkExit+" ") {
			break // a likely end: Watch checks the nonce
		}
	}
	return out, status, nil
}

// verifiedState reads the results server's state.json and returns it only if its MAC verifies
// under K for this job and attempt and its seq is not below the highest accepted (*maxSeq, which
// it advances). Anything else is ignored: never begun, never ended.
func (p *Provider) verifiedState(ctx context.Context, h provider.Handle, j *provider.JobSpec, maxSeq *int64, dbg bool) (agent.State, bool) {
	if p.http == nil || h.ResultsURL == "" {
		return agent.State{}, false
	}
	resp, err := p.results(ctx, h, "state.json", 0, hex.EncodeToString(j.Bearer[:]))
	if err != nil {
		return agent.State{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return agent.State{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return agent.State{}, false
	}
	st, err := agent.VerifyState(j.MacKey[:], raw, j.Job, hex.EncodeToString(j.Nonce[:]))
	if err != nil || st.Seq < *maxSeq {
		if dbg {
			why := "failed verification"
			if err == nil {
				why = "replayed seq"
			}
			fmt.Fprintf(debugOut, "watch: state ignored (%s)\n", why)
		}
		return agent.State{}, false
	}
	*maxSeq = st.Seq
	return st, true
}

// Output copies a results stream from off (spec 8.4 "Host side").
func (p *Provider) Output(ctx context.Context, h provider.Handle, s provider.Stream, off int64, w io.Writer) error {
	name := map[provider.Stream]string{provider.Stdout: "out.log", provider.Stderr: "err.log",
		provider.ResultFile: "result.json", provider.StateFile: "state.json"}[s]
	if name == "" {
		return fmt.Errorf("unknown stream %d", s)
	}
	j := jobOf(h.ID)
	if j == nil {
		return fmt.Errorf("pod %s was not launched by this process", h.ID)
	}
	resp, err := p.results(ctx, h, name, off, hex.EncodeToString(j.Bearer[:]))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return fmt.Errorf("%s: HTTP %d", name, resp.StatusCode)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

// Fetch downloads artifacts.tar.gz from a.Offset, capped (resumable with Range).
func (p *Provider) Fetch(ctx context.Context, h provider.Handle, a provider.ArtifactSpec, w io.Writer) error {
	j := jobOf(h.ID)
	if j == nil {
		return fmt.Errorf("pod %s was not launched by this process", h.ID)
	}
	resp, err := p.results(ctx, h, "artifacts.tar.gz", a.Offset, hex.EncodeToString(j.Bearer[:]))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return fmt.Errorf("artifacts: HTTP %d", resp.StatusCode)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, a.MaxCompressed-a.Offset+1))
	if err == nil && a.Offset+n > a.MaxCompressed {
		return fmt.Errorf("the artifact archive is over max_compressed")
	}
	return err
}

// tailWriter forwards a results stream to the sink and advances that stream's offset.
type tailWriter struct {
	out provider.Sink
	s   provider.Stream
	off map[provider.Stream]int64
}

func (w *tailWriter) Write(b []byte) (int, error) {
	if len(b) > 0 {
		w.out.Out(w.s, append([]byte(nil), b...))
		w.off[w.s] += int64(len(b))
	}
	return len(b), nil
}

// debugOut receives the BITC_DEBUG=watch trace.
var debugOut io.Writer = os.Stderr

func debugWatch() bool {
	for _, w := range strings.FieldsFunc(os.Getenv("BITC_DEBUG"), func(r rune) bool { return r == ',' || r == ' ' }) {
		if w == "watch" {
			return true
		}
	}
	return false
}

// traceSlice prints one line per log slice: no bearer, key or env, only shapes.
func (p *Provider) traceSlice(status int, lines []logLine, started time.Time, err error) {
	var kinds []string
	for _, l := range lines {
		if f := strings.Fields(l.line); len(f) > 0 && strings.HasPrefix(f[0], "__BITC_") {
			kinds = append(kinds, strings.TrimSuffix(strings.TrimPrefix(f[0], "__BITC_"), "__"))
		}
	}
	e := ""
	if err != nil {
		e = " err=" + strconv.Quote(err.Error())
	}
	fmt.Fprintf(debugOut, "watch: slice mode=tail status=%d lines=%d markers=%s elapsed=%s%s\n",
		status, len(lines), strings.Join(kinds, ","), time.Since(started).Round(time.Millisecond), e)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
