package agent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestResultMAC(t *testing.T) {
	k := []byte("0123456789abcdef0123456789abcdef")
	r := Sign(k, ResultFile{Exit: 3, OutBytes: 10, ErrBytes: 0, OutSHA256: "a", ErrSHA256: "b", ArtifactsSHA256: "c"})
	raw, _ := json.Marshal(r)
	if got, err := VerifyResult(k, raw); err != nil || got.Exit != 3 {
		t.Fatal(got, err)
	}
	forged := r
	forged.Exit = 0
	raw, _ = json.Marshal(forged)
	if _, err := VerifyResult(k, raw); err == nil {
		t.Fatal("forged exit accepted")
	}
	raw, _ = json.Marshal(r)
	if _, err := VerifyResult([]byte("another key another key another k"), raw); err == nil {
		t.Fatal("wrong key accepted")
	}
}

var peakKey = []byte("0123456789abcdef0123456789abcdef")

func peakBase() ResultFile {
	return ResultFile{Exit: 3, OutBytes: 10, ErrBytes: 2, OutSHA256: "a", ErrSHA256: "b", ArtifactsSHA256: "c"}
}

// signedPeak is a signed result carrying a signed peak; it fails the test if it carries none.
func signedPeak(t *testing.T, base ResultFile, peak int64) ResultFile {
	t.Helper()
	r := SignPeak(peakKey, Sign(peakKey, base), &peak)
	if r.PeakRSSKB == nil || r.PeakMAC == "" {
		t.Fatal("SignPeak added no peak")
	}
	return r
}

// peakMACOf is the peak MAC as the format defines it, written out here.
func peakMACOf(k []byte, mac, value string) string {
	m := hmac.New(sha256.New, k)
	m.Write([]byte("bitc-peak-v1\n" + mac + "\n" + value))
	return hex.EncodeToString(m.Sum(nil))
}

func TestPeakLeavesTheResultMACUnchanged(t *testing.T) {
	without := Sign(peakKey, peakBase())
	with := signedPeak(t, peakBase(), 2048)
	if with.MAC != without.MAC {
		t.Fatalf("mac %s with a peak, %s without", with.MAC, without.MAC)
	}
	if again := Sign(peakKey, with); again.MAC != without.MAC {
		t.Fatal("mac covers the peak")
	}
	raw, _ := json.Marshal(with)
	if _, err := VerifyResult(peakKey, raw); err != nil {
		t.Fatal(err)
	}
}

// A bitc from before the peak decodes only these fields and rebuilds this canonical list.
func TestResultWithAPeakVerifiesUnderTheOlderFieldList(t *testing.T) {
	raw, _ := json.Marshal(signedPeak(t, peakBase(), 2048))
	if !strings.Contains(string(raw), `"peak_rss_kb":2048`) || !strings.Contains(string(raw), `"peak_mac":"`) {
		t.Fatalf("no peak in result.json: %s", raw)
	}
	var old struct {
		Exit            int    `json:"exit"`
		OutBytes        int64  `json:"out_bytes"`
		ErrBytes        int64  `json:"err_bytes"`
		OutSHA256       string `json:"out_sha256"`
		ErrSHA256       string `json:"err_sha256"`
		ArtifactsSHA256 string `json:"artifacts_sha256"`
		MAC             string `json:"mac"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"exit": old.Exit, "out_bytes": old.OutBytes, "err_bytes": old.ErrBytes,
		"out_sha256": old.OutSHA256, "err_sha256": old.ErrSHA256, "artifacts_sha256": old.ArtifactsSHA256})
	m := hmac.New(sha256.New, peakKey)
	m.Write(b)
	if !hmac.Equal([]byte(hex.EncodeToString(m.Sum(nil))), []byte(old.MAC)) {
		t.Fatal("an older bitc would refuse this result")
	}
}

func TestResultWithoutAPeakVerifies(t *testing.T) {
	raw, _ := json.Marshal(SignPeak(peakKey, Sign(peakKey, peakBase()), nil))
	if strings.Contains(string(raw), "peak_") {
		t.Fatalf("an unknown peak is in result.json: %s", raw)
	}
	r, err := VerifyResult(peakKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	if p := VerifyPeak(peakKey, r); p != nil {
		t.Fatalf("a result without a peak gave %d", *p)
	}
}

func TestPeakMACFormat(t *testing.T) {
	r := signedPeak(t, peakBase(), 2048)
	if want := peakMACOf(peakKey, r.MAC, "2048"); r.PeakMAC != want {
		t.Fatalf("peak_mac %s, want %s", r.PeakMAC, want)
	}
	if p := VerifyPeak(peakKey, r); p == nil || *p != 2048 {
		t.Fatalf("a good peak gave %v", p)
	}
}

// A bad peak gives no figure and leaves the result itself valid.
func TestBadPeakMACGivesNoPeakAndKeepsTheResult(t *testing.T) {
	otherBase := peakBase()
	otherBase.OutSHA256 = "other"
	for name, c := range map[string]struct {
		k    []byte
		edit func(t *testing.T, r *ResultFile)
	}{
		"changed value": {peakKey, func(_ *testing.T, r *ResultFile) { v := int64(4096); r.PeakRSSKB = &v }},
		"missing mac":   {peakKey, func(_ *testing.T, r *ResultFile) { r.PeakMAC = "" }},
		"wrong key":     {[]byte("another key another key another k"), func(*testing.T, *ResultFile) {}},
		"copied mac":    {peakKey, func(t *testing.T, r *ResultFile) { r.PeakMAC = signedPeak(t, otherBase, 2048).PeakMAC }},
	} {
		t.Run(name, func(t *testing.T) {
			r := signedPeak(t, peakBase(), 2048)
			if p := VerifyPeak(peakKey, r); p == nil || *p != 2048 {
				t.Fatalf("the untouched peak gave %v", p)
			}
			c.edit(t, &r)
			if p := VerifyPeak(c.k, r); p != nil {
				t.Fatalf("accepted %d", *p)
			}
			raw, _ := json.Marshal(r)
			if _, err := VerifyResult(peakKey, raw); err != nil {
				t.Fatal("the result itself was refused: ", err)
			}
		})
	}
}

// Zero and negative are not figures, however well they are signed.
func TestSignedZeroOrNegativePeakIsNoPeak(t *testing.T) {
	for value, text := range map[int64]string{0: "0", -5: "-5"} {
		r := Sign(peakKey, peakBase())
		v := value
		r.PeakRSSKB, r.PeakMAC = &v, peakMACOf(peakKey, r.MAC, text)
		if p := VerifyPeak(peakKey, r); p != nil {
			t.Errorf("%d: accepted %d", value, *p)
		}
	}
}

// The agent signs no such figure in the first place.
func TestZeroOrNegativePeakIsNotSigned(t *testing.T) {
	for _, v := range []int64{0, -5} {
		if r := SignPeak(peakKey, Sign(peakKey, peakBase()), &v); r.PeakRSSKB != nil || r.PeakMAC != "" {
			t.Errorf("%d: signed as %v %q", v, r.PeakRSSKB, r.PeakMAC)
		}
	}
}

// A null, repeated or differently-cased peak key loses the peak and nothing else.
func TestOddPeakKeysLoseOnlyThePeak(t *testing.T) {
	raw, _ := json.Marshal(signedPeak(t, peakBase(), 2048))
	for _, extra := range []string{`"peak_rss_kb":null`, `"peak_mac":null`, `"peak_rss_kb":4096`, `"PEAK_RSS_KB":4096`} {
		odd := strings.TrimSuffix(string(raw), "}") + "," + extra + "}"
		r, err := VerifyResult(peakKey, []byte(odd))
		if err != nil || r.Exit != 3 {
			t.Errorf("%s: %+v %v", extra, r, err)
		}
		if p := VerifyPeak(peakKey, r); p != nil {
			t.Errorf("%s: accepted %d", extra, *p)
		}
	}
}

// Nor does a peak that does not even decode fail the result.
func TestPeakOfTheWrongTypeKeepsTheResult(t *testing.T) {
	for field, bad := range map[string]any{"peak_rss_kb": "lots", "peak_mac": 7} {
		raw, _ := json.Marshal(signedPeak(t, peakBase(), 2048))
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m[field] = bad
		raw, _ = json.Marshal(m)
		r, err := VerifyResult(peakKey, raw)
		if err != nil || r.Exit != 3 {
			t.Errorf("%s: %+v %v", field, r, err)
		}
		if p := VerifyPeak(peakKey, r); p != nil {
			t.Errorf("%s: accepted %d", field, *p)
		}
	}
}

// A bad peak excuses nothing else: encoding/json reports only the first type error it meets, so one
// in the peak must not hide one in a field the MAC covers.
func TestPeakOfTheWrongTypeHidesNoOtherError(t *testing.T) {
	raw, _ := json.Marshal(Sign(peakKey, ResultFile{OutSHA256: "a", ErrSHA256: "b", ArtifactsSHA256: "c"}))
	bad := strings.Replace(string(raw), `"exit":0`, `"peak_rss_kb":"lots","exit":"x"`, 1)
	if bad == string(raw) {
		t.Fatalf("no exit in %s", raw)
	}
	if r, err := VerifyResult(peakKey, []byte(bad)); err == nil {
		t.Fatalf("a result with a malformed exit was accepted: %+v", r)
	}
}

func TestStateMACBoundAndDistinct(t *testing.T) {
	k := []byte("0123456789abcdef0123456789abcdef")
	exit := 7
	s := SignState(k, State{Phase: "ended", Exit: &exit, Job: "j1", Nonce: "aa", Seq: 3, TS: 5})
	raw, _ := json.Marshal(s)
	if got, err := VerifyState(k, raw, "j1", "aa"); err != nil || got.Seq != 3 || *got.Exit != 7 {
		t.Fatal(got, err)
	}
	for name, c := range map[string]struct {
		k          []byte
		job, nonce string
	}{
		"wrong key":   {[]byte("another key another key another k"), "j1", "aa"},
		"other job":   {k, "j2", "aa"},
		"other nonce": {k, "j1", "bb"},
	} {
		if _, err := VerifyState(c.k, raw, c.job, c.nonce); err == nil {
			t.Fatal(name + " accepted")
		}
	}
	forged := s
	forged.Phase = "begun"
	raw, _ = json.Marshal(forged)
	if _, err := VerifyState(k, raw, "j1", "aa"); err == nil {
		t.Fatal("forged phase accepted")
	}
	if _, err := VerifyState(k, []byte(`{"phase":"begun"}`), "j1", "aa"); err == nil {
		t.Fatal("unsigned state accepted")
	}
	// a state MAC is never a result MAC
	r := Sign(k, ResultFile{Exit: 7})
	raw, _ = json.Marshal(map[string]any{"phase": "ended", "exit": 7, "job": "j1", "nonce": "aa", "mac": r.MAC})
	if _, err := VerifyState(k, raw, "j1", "aa"); err == nil {
		t.Fatal("result MAC accepted as state MAC")
	}
}
