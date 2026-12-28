package runpod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Exploded-views/bitc/internal/agent"
	"github.com/Exploded-views/bitc/internal/config"
	"github.com/Exploded-views/bitc/internal/provider"
)

func init() {
	provider.Register("runpod", provider.Factory{
		Endpoints: func(raw map[string]any) ([]string, error) {
			s, err := DecodeSettings(raw)
			if err != nil {
				return nil, err
			}
			return []string{s.APIBase, s.ProxyDomain}, nil
		},
		New: func(core *config.Provider, eff *config.Effective) (provider.Provider, error) {
			return New(core, eff)
		},
		SelfDelete: selfDelete,
		// one pod per job, deleted at the end: today's behaviour (providers delta S.2)
		SendEnv: func(map[string]any) provider.EnvLevel { return provider.EnvForced },
	})
}

type Provider struct {
	core  *config.Provider
	set   Settings
	api   *client
	http  *http.Client
	test  bool                              // [test] http_results
	scale func(time.Duration) time.Duration // [test] time_scale for Watch's and the upload's intervals
	// now and wait are Watch's clock; unset: time.Now and a timer. Tests set both.
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration)
	// worktree is the repository the upload transport bundles the job's commit from.
	worktree string
	// eff locates the accounting dir the upload bundle is kept under.
	eff *config.Effective
}

func New(core *config.Provider, eff *config.Effective) (*Provider, error) {
	s, err := DecodeSettings(core.Raw)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{}
	return &Provider{core: core, set: s, api: &client{base: strings.TrimRight(s.APIBase, "/"), key: core.APIKey, http: hc, timeout: requestBound(eff.Scale)},
		http: hc, test: eff.Test != nil && eff.Test.HTTPResults, scale: eff.Scale, worktree: eff.Worktree, eff: eff}, nil
}

func (p *Provider) Info() provider.Info {
	return provider.Info{Type: "runpod", Caps: provider.Caps{LiveLogs: true, Artifacts: true, Spend: true, SelfDelete: true, FallbackUntil: provider.UntilResource,
		SendEnv: provider.EnvForced},
		Endpoints: []string{p.set.APIBase, p.set.ProxyDomain}, Arch: []string{"amd64"}}
}

// price is what a size can cost per hour: the dearest type of its chain, because the type a pod
// was created on is not in its name and a create may land on any of them. An unknown size key
// gets the highest price of all.
func (p *Provider) price(size string) config.Micros {
	if z, ok := p.set.Sizes[size]; ok {
		return z.Worst()
	}
	return p.set.highest()
}

func (p *Provider) Preflight(_ context.Context, j *provider.JobSpec) error {
	if _, ok := p.set.Sizes[j.SizeKey]; !ok {
		return &provider.ErrIneligible{Why: fmt.Sprintf("size %q is not in [providers.runpod] sizes", j.SizeKey)}
	}
	return nil
}

// Estimate is price x (E - now) (spec 8.3), at the dearest CPU type the size could be created on:
// it runs before the create, so the cap check must hold for any type the create may land on.
func (p *Provider) Estimate(_ context.Context, j *provider.JobSpec) (config.Micros, error) {
	return config.Micros(float64(p.price(j.SizeKey)) * time.Until(j.Expiry).Hours()), nil
}

// createBody is the POST /v2/pods body (spec 8.7); under 100 KiB, checked before sending.
func (p *Provider) createBody(j *provider.JobSpec, as agent.Spec, z CPU) (map[string]any, error) {
	return p.createBodyIn(j, as, z, p.set.DataCenters)
}

// createBodyIn is createBody with dataCenterIds set to centres (none: the key is left out).
func (p *Provider) createBodyIn(j *provider.JobSpec, as agent.Spec, z CPU, centres []string) (map[string]any, error) {
	enc, err := as.Encode()
	if err != nil {
		return nil, err
	}
	env := make(map[string]string, len(p.set.PodEnv)+8)
	for k, v := range p.set.PodEnv { // first: the keys below are the provider's own, and BITC_ and RUNPOD_ names never get here
		env[k] = v
	}
	for k, v := range map[string]string{
		"BITC_SPEC": enc, "BITC_AGENT_SHA256": j.AgentSHA256,
		"BITC_DEADLINE": strconv.FormatInt(j.Deadline.Unix(), 10), "BITC_OWNER": j.Owner, "BITC_PROVIDER_TYPE": "runpod",
		"BITC_API_BASE": strings.TrimRight(p.set.APIBase, "/"),
	} {
		env[k] = v
	}
	image, start := p.set.Image, agent.Stub(j.AgentURL, j.AgentSHA256)
	if b := j.AgentBuild; b != nil { // the pod builds the agent in the pinned image (spec 8.4 step 1)
		image, start = b.Image, agent.StubBuild(as.CloneURL, b.Ref, b.Commit, b.SHA256)
		env["BITC_KNOWN_HOSTS"] = as.KnownHosts
	} else {
		env["BITC_AGENT_URL"] = j.AgentURL
	}
	if j.DeploySecret != "" && !p.upload() { // upload: no forge credential on the pod
		env["BITC_DEPLOY_KEY"] = "{{ RUNPOD_SECRET_" + j.DeploySecret + " }}"
	}
	body := map[string]any{ // the REST v2 shape (spec 8.7); the v1 keys are refused with a 422
		"name": j.Name, "image": image,
		"cpu":   map[string]any{"id": z.CPUType, "vcpuCount": z.VCPU},
		"cloud": p.set.Cloud, "disk": int(p.set.Disk >> 30), "ports": []string{fmt.Sprintf("%d/http", p.set.Port)},
		"entrypoint": []string{"/bin/sh", "-c"}, "cmd": []string{start},
		"env": env,
	}
	if len(centres) > 0 {
		body["dataCenterIds"] = append([]string(nil), centres...)
	}
	b, _ := json.Marshal(body)
	if len(b) >= 100<<10 {
		return nil, &provider.ErrIneligible{Why: fmt.Sprintf("the create request is %d bytes (limit 100 KiB)", len(b))}
	}
	return body, nil
}

// AgentSpec is set by the orchestration before Launch.
var AgentSpec func(j *provider.JobSpec) agent.Spec

func (p *Provider) Launch(ctx context.Context, j *provider.JobSpec) (provider.Handle, error) {
	if AgentSpec == nil {
		return provider.Handle{}, errors.New("runpod: no agent spec builder")
	}
	as := AgentSpec(j)
	if !as.Unprivileged || as.TestRoot == "" { // a fake pod binds any free loopback port
		as.Port = p.set.Port
	}
	// Upload transport: the bundle is built before the first POST, so an input problem creates
	// nothing. It stays on disk until Watch has sent it, or Teardown, or a failed Launch removes it.
	var up *upload
	var bundleCode string
	if p.upload() {
		var err error
		if up, bundleCode, err = p.makeUpload(ctx, j, as.Job); err != nil {
			return provider.Handle{}, provider.Unmade(err)
		}
		defer func() {
			if up != nil { // not handed to the job record: no pod holds it
				up.close()
			}
		}()
	}
	chain := p.set.Sizes[j.SizeKey].Chain()
	// The walk is type-major: every data centre of the preferred CPU type before the next type, so
	// price stays the first preference. The pool's list replaces the provider's; with none, there is
	// one attempt per type and no dataCenterIds, as before.
	centres := j.DataCenters
	if len(centres) == 0 {
		centres = p.set.DataCenters
	}
	type attempt struct {
		cpu    CPU
		centre string // "" when no data centre is configured
	}
	var plan []attempt
	for _, c := range chain {
		if len(centres) == 0 {
			plan = append(plan, attempt{cpu: c})
		}
		for _, dc := range centres {
			plan = append(plan, attempt{c, dc})
		}
	}
	where := func(centre string) string {
		if centre == "" {
			return ""
		}
		return " in " + centre
	}
	var code int
	var resp []byte
	var used CPU
	var note string
	for i, a := range plan {
		var ids []string
		if a.centre != "" {
			ids = []string{a.centre}
		}
		body, err := p.createBodyIn(j, as, a.cpu, ids)
		if err != nil {
			return provider.Handle{}, err
		}
		if bundleCode != "" {
			body["env"].(map[string]string)["BITC_CODE"] = bundleCode
		}
		code, resp, err = p.api.do(ctx, "POST", "/v2/pods", body)
		if err != nil {
			return provider.Handle{}, &provider.ErrTransient{Why: "create: " + err.Error()}
		}
		used = a.cpu
		// Only a no-capacity answer moves to the next (type, centre): any other answer (auth,
		// ineligible, 429/5xx, a network error) ends the create here, as it does for a one-type size.
		if noCapacity(code, resp) && i < len(plan)-1 {
			continue
		}
		if noCapacity(code, resp) && len(plan) > 1 {
			tried := make([]string, len(chain))
			for k, t := range chain {
				tried[k] = t.CPUType
			}
			if len(centres) == 0 {
				return provider.Handle{}, &provider.ErrTransient{Why: fmt.Sprintf("create: size %s: no capacity for any CPU type (tried %s)",
					j.SizeKey, strings.Join(tried, ", "))}
			}
			return provider.Handle{}, &provider.ErrTransient{Why: fmt.Sprintf("create: size %s: no capacity for any CPU type in any data centre (tried CPU types %s in data centres %s)",
				j.SizeKey, strings.Join(tried, ", "), strings.Join(centres, ", "))}
		}
		if i > 0 {
			note = fmt.Sprintf("size %s: no capacity for %s%s, created on %s%s (%d vcpu, %s/h)", j.SizeKey,
				plan[0].cpu.CPUType, where(plan[0].centre), a.cpu.CPUType, where(a.centre), a.cpu.VCPU, a.cpu.USDPerHour.Dollars())
		}
		break
	}
	if err := mapHTTP(code, resp, "create"); err != nil {
		return provider.Handle{}, err
	}
	var pod struct{ ID string }
	if json.Unmarshal(resp, &pod) != nil || pod.ID == "" {
		return provider.Handle{}, &provider.ErrTransient{Why: "create: no pod id in the response"}
	}
	if p.set.CostCenter != "" {
		if err := p.attribute(ctx, pod.ID); err != nil {
			return provider.Handle{}, err
		}
	}
	jobsMu.Lock()
	jobs[pod.ID] = j
	if up != nil {
		uploads[pod.ID] = up
	}
	jobsMu.Unlock()
	up = nil // the job record owns the bundle now
	return provider.Handle{ID: pod.ID, Name: j.Name, ResultsURL: p.resultsURL(pod.ID), USDPerHour: used.USDPerHour, Note: note}, nil
}

// attribute puts a created pod in the configured cost centre and reads it back. It fails closed:
// on any failure the pod is deleted first (on a context that outlives a cancelled ctx) and the
// error is an *provider.ErrAttached for the pod, because the create already carried the job's
// input (spec 8.1): core tears the pod down again by id, the call ends 75, and there is no create
// retry and no fallback. The text ends "; pod deleted" or "; pod not confirmed gone". It never
// carries the API key, the env or a request body, and only the first line of the API's message.
func (p *Provider) attribute(ctx context.Context, podID string) error {
	cc := p.set.CostCenter
	fail := func(refused bool, why string) error {
		gone := "pod deleted"
		if !p.deleteGone(ctx, podID) {
			gone = "pod not confirmed gone"
		}
		why = "cost centre: " + why + "; " + gone
		var inner error = &provider.ErrTransient{Why: why}
		if refused {
			inner = &CostCentreRefused{Why: why}
		}
		return &provider.ErrAttached{ID: podID, Err: inner}
	}
	code, resp, err := p.api.do(ctx, "PUT", "/v2/cost-centers/"+url.PathEscape(cc)+"/POD/"+url.PathEscape(podID), nil)
	if err != nil {
		return fail(false, "attach: network error")
	}
	if code < 200 || code >= 300 {
		why := fmt.Sprintf("attach refused (http %d)", code)
		if m := apiMessage(resp); m != "" {
			why += ": " + m
		}
		// A fixed setup reason pauses the provider: 401 or 403 (the key lacks the billing scope),
		// 404 (no such cost centre), 409 (the pod is already in another centre).
		return fail(code == 401 || code == 403 || code == 404 || code == 409, why)
	}
	code, resp, err = p.api.do(ctx, "GET", "/v2/pods/"+url.PathEscape(podID), nil)
	if err != nil {
		return fail(false, "read-back: network error")
	}
	if code < 200 || code >= 300 {
		// Transient even for a 401 or 403: the PUT just succeeded with this same key, so the key
		// is not what is wrong, and pausing the provider on a read-back would be a false verdict.
		return fail(false, fmt.Sprintf("read-back failed (http %d)", code))
	}
	var pd struct {
		CostCenter struct {
			ID string `json:"id"`
		} `json:"costCenter"`
	}
	if json.Unmarshal(resp, &pd) != nil || pd.CostCenter.ID != cc {
		return fail(false, "read-back does not show the pod in the configured cost centre")
	}
	return nil
}

// CostCentreRefused is a cost-centre attach the API refused for a fixed setup reason: 401 or 403
// (the key lacks the billing scope), 404 (no such cost centre) or 409 (the pod is already in
// another centre). It wraps a provider-side *provider.ErrUnavailable (errors.As finds it, never
// Local) and PausesAfterAttach is true, so although the pod was created and the call ends 75, core
// writes one pause record and the next job does not create a pod that would be refused the same way.
type CostCentreRefused struct{ Why string }

func (e *CostCentreRefused) Error() string { return e.Why }

// Unwrap gives the provider-side unavailable error pauseWorthy looks for.
func (e *CostCentreRefused) Unwrap() error { return &provider.ErrUnavailable{Why: e.Why} }

// PausesAfterAttach: a refused attach still pauses the provider after the pod was created.
func (e *CostCentreRefused) PausesAfterAttach() bool { return true }

// deleteGone deletes a pod and reports whether it is gone (2xx or 404). It runs on a context
// that outlives a cancelled ctx (Teardown bounds it to 10 s), so a cancelled launch still cleans up.
func (p *Provider) deleteGone(ctx context.Context, id string) bool {
	return p.Teardown(context.WithoutCancel(ctx), id) == nil
}

// resultsURL: https://<pod>-<port>.<proxy_domain>/v1/; with [test] http_results the loopback
// form http://<proxy_domain>/<pod>-<port>/v1/ (proxy_domain is then 127.0.0.1:<port>).
func (p *Provider) resultsURL(id string) string {
	if p.test {
		return fmt.Sprintf("http://%s/%s-%d/v1/", p.set.ProxyDomain, id, p.set.Port)
	}
	return fmt.Sprintf("https://%s-%d.%s/v1/", id, p.set.Port, p.set.ProxyDomain)
}

type pod struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Status    string            `json:"status"`
	Desired   string            `json:"desiredStatus"` // v1 name; read only when `status` is absent
	CreatedAt string            `json:"createdAt"`
	StartedAt string            `json:"startedAt"` // v2: the time of the pod's latest start; a restart changes it
	Cost      float64           `json:"cost"`      // v2: current USD per hour
	CostPerHr float64           `json:"costPerHr"` // v1 name; read only when `cost` is absent
	Env       map[string]string `json:"env"`
}

func (pd pod) state() string {
	if pd.Status != "" {
		return pd.Status
	}
	return pd.Desired
}

func (pd pod) apiCost() float64 {
	if pd.Cost != 0 {
		return pd.Cost
	}
	return pd.CostPerHr
}

func (p *Provider) List(ctx context.Context, prefixes []string) ([]provider.Resource, error) {
	code, h, b, err := p.api.doHeader(ctx, "GET", "/v2/pods?limit=1000", nil)
	if err != nil || code != 200 {
		why := fmt.Sprintf("cannot list live resources (HTTP %d)", code)
		if code == http.StatusTooManyRequests {
			return nil, rateLimited(h, why)
		}
		return nil, &provider.ErrTransient{Why: why}
	}
	var pods []pod
	if err := json.Unmarshal(b, &pods); err != nil {
		var wrapped struct{ Pods []pod }
		if json.Unmarshal(b, &wrapped) != nil {
			return nil, &provider.ErrTransient{Why: "cannot parse the pod list"}
		}
		pods = wrapped.Pods
	}
	var out []provider.Resource
	for _, pd := range pods {
		for _, pre := range prefixes {
			if !strings.HasPrefix(pd.Name, pre) {
				continue
			}
			r, ok := ParseName(strings.TrimSuffix(pre, "-"), pd.Name)
			created, cerr := time.Parse(time.RFC3339, pd.CreatedAt)
			if !ok || cerr != nil { // unparsable: counted at the highest price and longest span (RL10)
				r = provider.Resource{Name: pd.Name, SizeKey: "", Expires: time.Time{}}
			}
			r.ID, r.Created, r.State = pd.ID, created, strings.ToLower(pd.state())
			price := p.price(r.SizeKey)
			if cost := config.Micros(pd.apiCost() * 1e6); cost > price {
				price = cost
			}
			r.USDPerHour = price
			out = append(out, r)
			break // one pod, one row, even when two prefixes match
		}
	}
	return out, nil
}

func (p *Provider) Spend(ctx context.Context) (config.Micros, error) {
	code, b, err := p.api.do(ctx, "GET", "/v2/billing/pods?bucketSize=day&lastN=1", nil)
	if err != nil || code != 200 {
		return 0, &provider.ErrTransient{Why: fmt.Sprintf("cannot read today's spend (HTTP %d)", code)}
	}
	var bill struct {
		Records []struct {
			TotalAmount float64 `json:"totalAmount"`
		} `json:"records"`
	}
	if err := json.Unmarshal(b, &bill); err != nil {
		return 0, &provider.ErrTransient{Why: "cannot parse today's spend"}
	}
	var sum float64
	for _, r := range bill.Records {
		sum += r.TotalAmount
	}
	return config.Micros(sum * 1e6), nil
}

func (p *Provider) Owner(ctx context.Context, id string) (string, error) {
	code, b, err := p.api.do(ctx, "GET", "/v2/pods/"+id, nil)
	if err != nil || code != 200 {
		return "", fmt.Errorf("get pod %s: HTTP %d", id, code)
	}
	var pd pod
	if err := json.Unmarshal(b, &pd); err != nil {
		return "", err
	}
	return pd.Env["BITC_OWNER"], nil
}

func (p *Provider) Teardown(ctx context.Context, id string) error {
	if up := takeUpload(id); up != nil { // the bundle never outlives the pod
		up.close()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	code, h, _, err := p.api.doHeader(ctx, "DELETE", "/v2/pods/"+id, nil)
	if err != nil {
		return err
	}
	if code == 404 || (code >= 200 && code < 300) {
		return nil
	}
	if code == http.StatusTooManyRequests {
		return rateLimited(h, fmt.Sprintf("teardown %s: HTTP %d", id, code))
	}
	return fmt.Errorf("teardown %s: HTTP %d", id, code)
}

// status is the pod's status, "gone" on 404.
// statusStart is status plus the pod's startedAt ("" when the API omits it).
func (p *Provider) statusStart(ctx context.Context, id string) (string, string, error) {
	code, b, err := p.api.do(ctx, "GET", "/v2/pods/"+id, nil)
	if err != nil {
		return "", "", err
	}
	if code == 404 {
		return "gone", "", nil
	}
	var pd pod
	_ = json.Unmarshal(b, &pd)
	return pd.state(), pd.StartedAt, nil
}

// results GETs a results-server file from off, never with the API key.
func (p *Provider) results(ctx context.Context, h provider.Handle, name string, off int64, bearer string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", h.ResultsURL+name, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	if off > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
	}
	return doBounded(ctx, p.http, req, requestBound(p.scale)) // a stalled read must not block Watch
}

// jobs maps a pod id to its job spec (bearer, nonce, deadline) for Watch, Output and Fetch.
var (
	jobsMu sync.Mutex
	jobs   = map[string]*provider.JobSpec{}
)

func jobOf(id string) *provider.JobSpec {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	return jobs[id]
}
