// Package runpod is the RunPod provider (spec 8.7): CPU pods over REST v2.
package runpod

import (
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/Exploded-views/bitc/internal/config"
)

// CPU is one CPU type a size can be created on, with the vcpu count and price that go with it.
type CPU struct {
	CPUType    string
	VCPU       int
	USDPerHour config.Micros
}

// costCentreID is the shape of a RunPod cost-centre id (cost_center).
var costCentreID = regexp.MustCompile(`^[a-z0-9]{1,64}$`)

// maxFallback bounds a size's fallback list (spec 8.7).
const maxFallback = 4

// Size is the preferred CPU type (the three flat fields) and, in order, the types to try when
// the one before has no capacity.
type Size struct {
	CPUType    string
	VCPU       int
	USDPerHour config.Micros
	Fallback   []CPU
}

// Chain is the preferred type followed by the fallbacks, in the order a create tries them.
func (z Size) Chain() []CPU {
	return append([]CPU{{z.CPUType, z.VCPU, z.USDPerHour}}, z.Fallback...)
}

// Worst is the highest price of any type in the chain: what a create of this size could cost.
func (z Size) Worst() config.Micros {
	h := z.USDPerHour
	for _, c := range z.Fallback {
		h = max(h, c.USDPerHour)
	}
	return h
}

// decodeCPU reads {cpu_type, vcpu, usd_per_hour} (exactly those keys) from t, ignoring the
// extra keys named in skip. A fallback entry's price must be above zero.
func decodeCPU(t map[string]any, skip int, positivePrice bool) (CPU, bool) {
	ct, _ := t["cpu_type"].(string)
	vcpu, _ := t["vcpu"].(int64)
	price, perr := config.ParseMoney(t["usd_per_hour"])
	if ct == "" || vcpu < 1 || perr != nil || len(t)-skip != 3 || (positivePrice && price <= 0) {
		return CPU{}, false
	}
	return CPU{ct, int(vcpu), price}, true
}

// decodeFallback reads sizes.<name>.fallback: one to maxFallback tables, each a CPU type not
// already in the chain.
func decodeFallback(name string, raw any, preferred string) ([]CPU, error) {
	var list []map[string]any
	switch l := raw.(type) {
	case []map[string]any:
		list = l
	case []any:
		for i, e := range l {
			t, ok := e.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("sizes.%s.fallback[%d] needs exactly cpu_type, vcpu and usd_per_hour", name, i)
			}
			list = append(list, t)
		}
	default:
		return nil, fmt.Errorf("sizes.%s.fallback must be a list of 1 to %d tables", name, maxFallback)
	}
	if len(list) < 1 || len(list) > maxFallback {
		return nil, fmt.Errorf("sizes.%s.fallback must be a list of 1 to %d tables", name, maxFallback)
	}
	seen := map[string]bool{preferred: true}
	out := make([]CPU, 0, len(list))
	for i, t := range list {
		c, ok := decodeCPU(t, 0, true)
		if !ok {
			return nil, fmt.Errorf("sizes.%s.fallback[%d] needs exactly cpu_type, a vcpu >= 1 and a usd_per_hour > 0", name, i)
		}
		if seen[c.CPUType] {
			return nil, fmt.Errorf("sizes.%s.fallback[%d]: cpu_type %q is already in the size's chain", name, i, c.CPUType)
		}
		seen[c.CPUType] = true
		out = append(out, c)
	}
	return out, nil
}

// decodeDataCenters reads data_centers: an ordered list of 1 to config.MaxDataCenters IDs, each
// checked by charset and length only (RunPod refuses an unknown ID at create).
func decodeDataCenters(v any) ([]string, error) {
	var ids []string
	switch l := v.(type) {
	case []string:
		ids = l
	case []any:
		for i, e := range l {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("data_centers[%d] must be a string", i)
			}
			ids = append(ids, s)
		}
	default:
		return nil, fmt.Errorf("data_centers must be a list of 1 to %d data-centre IDs", config.MaxDataCenters)
	}
	if why := config.DataCenterListProblem(ids); why != "" {
		return nil, fmt.Errorf("data_centers %s", why)
	}
	return ids, nil
}

type Settings struct {
	Image, APIBase, ProxyDomain, Cloud, DataCenter string
	DataCenters                                    []string
	Sizes                                          map[string]Size
	Disk                                           config.Size
	Port                                           int
	// PodEnv is [providers.runpod] pod_env: host-set variables for the pod env at create, never
	// the job's (the agent builds the job env from the spec alone). Values are never logged.
	PodEnv map[string]string
	// CostCenter is [providers.runpod] cost_center: the RunPod cost-centre id every created pod is
	// attributed to; "" attributes nothing (no extra call).
	CostCenter string
	// LogInterval and StatusInterval are log_interval and status_interval: how often Watch asks
	// the API for the log after BEGIN and for the pod's status; 0 means the default.
	LogInterval, StatusInterval time.Duration
}

// The bounds of log_interval and status_interval.
const (
	minInterval = 5 * time.Second
	maxInterval = 5 * time.Minute
)

// decodeInterval reads log_interval or status_interval.
func decodeInterval(k string, v any) (time.Duration, error) {
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("%s must be a string", k)
	}
	d, err := config.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%s %w", k, err)
	}
	if d < minInterval || d > maxInterval {
		return 0, fmt.Errorf("%s must be %s to %s", k, config.FormatDuration(minInterval), config.FormatDuration(maxInterval))
	}
	return d, nil
}

// DecodeSettings decodes the provider-specific keys strictly (spec 8.5, 8.7).
func DecodeSettings(raw map[string]any) (Settings, error) {
	s := Settings{APIBase: "https://api.runpod.io", ProxyDomain: "proxy.runpod.net", Cloud: "SECURE", Disk: 40 << 30, Port: 8090, Sizes: map[string]Size{}}
	str := func(k string) (string, error) {
		v, ok := raw[k].(string)
		if !ok {
			return "", fmt.Errorf("%s must be a string", k)
		}
		return v, nil
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var err error
	for _, k := range keys {
		switch k {
		case "image":
			s.Image, err = str(k)
		case "api_base":
			s.APIBase, err = str(k)
		case "proxy_domain":
			s.ProxyDomain, err = str(k)
		case "cloud":
			s.Cloud, err = str(k)
			if err == nil && s.Cloud != "SECURE" && s.Cloud != "COMMUNITY" {
				err = fmt.Errorf("cloud must be SECURE or COMMUNITY")
			}
		case "data_center":
			s.DataCenter, err = str(k)
			if err == nil && !config.ValidDataCenterID(s.DataCenter) {
				err = fmt.Errorf("data_center %q must match ^[A-Z0-9][A-Z0-9-]{1,31}$", s.DataCenter)
			}
		case "data_centers":
			s.DataCenters, err = decodeDataCenters(raw[k])
		case "cost_center":
			v, ok := raw[k].(string)
			if !ok || !costCentreID.MatchString(v) {
				err = fmt.Errorf("cost_center must be a RunPod cost-centre id (1 to 64 of a-z and 0-9)")
				break
			}
			s.CostCenter = v
		case "disk":
			var v string
			if v, err = str(k); err == nil {
				s.Disk, err = config.ParseSize(v)
			}
		case "port":
			n, ok := raw[k].(int64)
			if !ok || n < 1 || n > 65535 {
				err = fmt.Errorf("port must be 1..65535")
			}
			s.Port = int(n)
		case "log_interval":
			s.LogInterval, err = decodeInterval(k, raw[k])
		case "status_interval":
			s.StatusInterval, err = decodeInterval(k, raw[k])
		case "pod_env":
			s.PodEnv, err = decodePodEnv(raw[k])
		case "sizes":
			m, ok := raw[k].(map[string]any)
			if !ok {
				return s, fmt.Errorf("sizes must be a table")
			}
			for name, v := range m {
				if !config.ValidSizeKey(name) {
					return s, fmt.Errorf("size key %q must match [a-z0-9]{1,10}", name)
				}
				t, ok := v.(map[string]any)
				fbRaw, hasFB := t["fallback"]
				skip := 0
				if hasFB {
					skip = 1
				}
				c, good := decodeCPU(t, skip, false)
				if !ok || !good {
					return s, fmt.Errorf("sizes.%s needs exactly cpu_type, vcpu and usd_per_hour (and optionally fallback)", name)
				}
				z := Size{CPUType: c.CPUType, VCPU: c.VCPU, USDPerHour: c.USDPerHour}
				if hasFB {
					var ferr error
					if z.Fallback, ferr = decodeFallback(name, fbRaw, z.CPUType); ferr != nil {
						return s, ferr
					}
				}
				s.Sizes[name] = z
			}
		default:
			return s, fmt.Errorf("unknown key %s", k)
		}
		if err != nil {
			return s, err
		}
	}
	if s.DataCenter != "" {
		if _, both := raw["data_centers"]; both {
			return s, fmt.Errorf("data_center and data_centers cannot both be set (data_centers is the ordered list; data_center is its one-entry form)")
		}
		s.DataCenters = []string{s.DataCenter}
	}
	if s.Image == "" {
		return s, fmt.Errorf("image is required")
	}
	if _, ok := raw["sizes"]; !ok {
		return s, fmt.Errorf("sizes is required")
	}
	return s, nil
}

// highest is the price for unknown size keys (spec 8.7): the dearest type of any size, fallbacks included.
func (s Settings) highest() config.Micros {
	var h config.Micros
	for _, z := range s.Sizes {
		h = max(h, z.Worst())
	}
	return h
}
