package agent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
)

// ResultFile is result.json in the pod (spec 8.4 step 6).
type ResultFile struct {
	Exit            int    `json:"exit"`
	OutBytes        int64  `json:"out_bytes"`
	ErrBytes        int64  `json:"err_bytes"`
	OutSHA256       string `json:"out_sha256"`
	ErrSHA256       string `json:"err_sha256"`
	ArtifactsSHA256 string `json:"artifacts_sha256"`
	MAC             string `json:"mac"`

	// The command's peak resident set in KiB and its own MAC. Neither is covered by mac.
	PeakRSSKB *int64 `json:"peak_rss_kb,omitempty"`
	PeakMAC   string `json:"peak_mac,omitempty"`
}

// peakDomain separates a peak MAC from the result and state MACs.
const peakDomain = "bitc-peak-v1\n"

// peakMAC binds peak to one result through that result's mac.
func peakMAC(k []byte, mac string, peak int64) string {
	m := hmac.New(sha256.New, k)
	m.Write([]byte(peakDomain + mac + "\n" + strconv.FormatInt(peak, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

// SignPeak adds peak and its MAC to the already signed r. An unknown peak adds nothing.
func SignPeak(k []byte, r ResultFile, peak *int64) ResultFile {
	if peak == nil || *peak <= 0 {
		return r
	}
	v := *peak
	r.PeakRSSKB, r.PeakMAC = &v, peakMAC(k, r.MAC, v)
	return r
}

// VerifyPeak is the peak of r, a result that VerifyResult accepted, if it is positive and its MAC
// verifies under K, else nil.
func VerifyPeak(k []byte, r ResultFile) *int64 {
	if r.PeakRSSKB == nil || *r.PeakRSSKB <= 0 {
		return nil
	}
	v := *r.PeakRSSKB
	if !hmac.Equal([]byte(peakMAC(k, r.MAC, v)), []byte(r.PeakMAC)) {
		return nil
	}
	return &v
}

// canonical is the JSON of every field but mac, keys sorted, no spaces.
func canonical(r ResultFile) []byte {
	b, _ := json.Marshal(map[string]any{"exit": r.Exit, "out_bytes": r.OutBytes, "err_bytes": r.ErrBytes,
		"out_sha256": r.OutSHA256, "err_sha256": r.ErrSHA256, "artifacts_sha256": r.ArtifactsSHA256})
	return b
}

func Sign(k []byte, r ResultFile) ResultFile {
	m := hmac.New(sha256.New, k)
	m.Write(canonical(r))
	r.MAC = hex.EncodeToString(m.Sum(nil))
	return r
}

// VerifyResult accepts result.json only if its MAC verifies under K. A peak that does not decode is
// a bad peak, not a bad result, so the two peak fields are decoded apart from the others.
func VerifyResult(k []byte, raw []byte) (ResultFile, error) {
	var w struct {
		ResultFile
		Peak    json.RawMessage `json:"peak_rss_kb"` // these two shadow ResultFile's own
		PeakMAC json.RawMessage `json:"peak_mac"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return w.ResultFile, err
	}
	r := w.ResultFile
	if json.Unmarshal(w.Peak, &r.PeakRSSKB) != nil || json.Unmarshal(w.PeakMAC, &r.PeakMAC) != nil {
		r.PeakRSSKB, r.PeakMAC = nil, "" // absent or of the wrong type
	}
	want := Sign(k, r).MAC
	if !hmac.Equal([]byte(want), []byte(r.MAC)) {
		return r, errors.New("result failed verification")
	}
	return r, nil
}

// stateDomain separates a state MAC from a result MAC: the state MAC input starts with it, the
// result MAC input (a JSON object) never does.
const stateDomain = "bitc-state-v1\n"

// State is state.json: the phase, bound to one job and one attempt (nonce M), ordered by Seq
// and MACed with K like result.json (spec 8.4).
type State struct {
	Phase string `json:"phase"`
	Exit  *int   `json:"exit,omitempty"`
	Job   string `json:"job"`
	Nonce string `json:"nonce"`
	Seq   int64  `json:"seq"`
	TS    int64  `json:"ts"`
	MAC   string `json:"mac"`
}

func stateCanonical(s State) []byte {
	b, _ := json.Marshal(map[string]any{"phase": s.Phase, "exit": s.Exit, "job": s.Job,
		"nonce": s.Nonce, "seq": s.Seq, "ts": s.TS})
	return append([]byte(stateDomain), b...)
}

func SignState(k []byte, s State) State {
	m := hmac.New(sha256.New, k)
	m.Write(stateCanonical(s))
	s.MAC = hex.EncodeToString(m.Sum(nil))
	return s
}

// VerifyState accepts state.json only if its MAC verifies under K and it names this job and
// this attempt's nonce.
func VerifyState(k []byte, raw []byte, job, nonce string) (State, error) {
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, err
	}
	if !hmac.Equal([]byte(SignState(k, s).MAC), []byte(s.MAC)) || s.Job != job || s.Nonce != nonce {
		return State{}, errors.New("state failed verification")
	}
	return s, nil
}
