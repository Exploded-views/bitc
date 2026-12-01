package config

import (
	"reflect"
	"strings"
	"testing"
)

// the "runpod" type is the stand-in of runpod_stand_in_test.go

func dcHost(provKeys, poolKeys string) string {
	return "version = 1\n[host]\nexperimental_remote = true\n[providers.runpod]\ndaily_usd = 1\n" + provKeys +
		"[pools.heavy]\n[pools.heavy.remote_limits]\n" + poolKeys
}

func TestPoolDataCentersReplaceTheProvidersList(t *testing.T) {
	pinLinux(t)
	e := mustLoad(t, newFixture(t, dcHost("data_centers = [\"EU-RO-1\"]\n", "data_centers = { runpod = [\"US-CA-2\", \"US-TX-3\"] }\n"), ""))
	got := e.Pools["heavy"].RemoteDCs["runpod"]
	if !reflect.DeepEqual(got, []string{"US-CA-2", "US-TX-3"}) {
		t.Fatalf("pool list %v", got)
	}
	if e.Pools["heavy"].RemoteUSOnly {
		t.Error("us_only must default to false")
	}
	e = mustLoad(t, newFixture(t, dcHost("", "size = { runpod = \"cpu8\" }\n"), ""))
	if len(e.Pools["heavy"].RemoteDCs) != 0 {
		t.Errorf("a pool with no list has %v", e.Pools["heavy"].RemoteDCs)
	}
}

func TestPoolDataCentersAreValidated78(t *testing.T) {
	pinLinux(t)
	nine := `"US-A1", "US-A2", "US-A3", "US-A4", "US-A5", "US-A6", "US-A7", "US-A8", "US-A9"`
	for name, c := range map[string]struct{ val, msg string }{
		"empty list":   {`{ runpod = [] }`, "remote_limits.data_centers.runpod"},
		"nine entries": {`{ runpod = [` + nine + `] }`, "remote_limits.data_centers.runpod"},
		"lower case":   {`{ runpod = ["us-ca-2"] }`, `"us-ca-2"`},
		"underscore":   {`{ runpod = ["US_CA_2"] }`, `"US_CA_2"`},
		"one char":     {`{ runpod = ["U"] }`, `"U"`},
		"33 chars":     {`{ runpod = ["U` + strings.Repeat("A", 32) + `"] }`, "remote_limits.data_centers.runpod"},
		"repeated":     {`{ runpod = ["US-CA-2", "US-CA-2"] }`, `"US-CA-2"`},
		"not a list":   {`{ runpod = "US-CA-2" }`, ""},
		"other type":   {`{ ssh = ["US-CA-2"] }`, "remote_limits.data_centers.ssh"},
	} {
		_, err := newFixture(t, dcHost("", "data_centers = "+c.val+"\n"), "").load()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if c.msg != "" {
			expect78(t, err, c.msg)
		}
	}
	// 32 characters and eight entries are the limits
	ok := `{ runpod = ["U` + strings.Repeat("A", 31) + `", "US-A2", "US-A3", "US-A4", "US-A5", "US-A6", "US-A7", "US-A8"] }`
	mustLoad(t, newFixture(t, dcHost("", "data_centers = "+ok+"\n"), ""))
}

func TestUSOnlyRefusesANonUSDataCenter78(t *testing.T) {
	pinLinux(t)
	for _, id := range []string{"CA-MTL-1", "EU-RO-1"} {
		// in the pool's list
		_, err := newFixture(t, dcHost("", "us_only = true\ndata_centers = { runpod = [\"US-CA-2\", \""+id+"\"] }\n"), "").load()
		expect78(t, err, "pools.heavy", "us_only", `"`+id+`"`)
		// in the provider's list, the pool having none
		_, err = newFixture(t, dcHost("data_centers = [\""+id+"\"]\n", "us_only = true\n"), "").load()
		expect78(t, err, "pools.heavy", "us_only", `"`+id+`"`)
		// in the provider's one-entry key
		_, err = newFixture(t, dcHost("data_center = \""+id+"\"\n", "us_only = true\n"), "").load()
		expect78(t, err, "pools.heavy", "us_only", `"`+id+`"`)
	}
}

func TestUSOnlyWithNoDataCentersIs78(t *testing.T) {
	pinLinux(t)
	_, err := newFixture(t, dcHost("", "us_only = true\n"), "").load()
	expect78(t, err, "pools.heavy", "us_only", "no data centre")
}

func TestUSOnlyAcceptsAllUSLists(t *testing.T) {
	pinLinux(t)
	e := mustLoad(t, newFixture(t, dcHost("", "us_only = true\ndata_centers = { runpod = [\"US-CA-2\", \"US-TX-3\"] }\n"), ""))
	if !e.Pools["heavy"].RemoteUSOnly {
		t.Error("us_only = true was not kept")
	}
	mustLoad(t, newFixture(t, dcHost("data_centers = [\"US-CA-2\", \"US-GA-1\"]\n", "us_only = true\n"), ""))
	mustLoad(t, newFixture(t, dcHost("data_center = \"US-CA-2\"\n", "us_only = true\n"), ""))
	// the pool's list is the one in effect: a pool list of US centres passes over a non-US provider list
	mustLoad(t, newFixture(t, dcHost("data_centers = [\"EU-RO-1\"]\n", "us_only = true\ndata_centers = { runpod = [\"US-CA-2\"] }\n"), ""))
	// us_only = false checks nothing
	mustLoad(t, newFixture(t, dcHost("data_centers = [\"EU-RO-1\"]\n", "us_only = false\n"), ""))
}

func TestPoolDataCenterKeysAreHostOnly(t *testing.T) {
	pinLinux(t)
	for _, repo := range []string{
		"version = 1\n[pools.heavy.remote_limits]\nus_only = true\n",
		"version = 1\n[pools.heavy.remote_limits]\nus_only = false\n",
		"version = 1\n[pools.heavy.remote_limits]\ndata_centers = { runpod = [\"US-CA-2\"] }\n",
	} {
		_, err := newFixture(t, dcHost("", "size = { runpod = \"cpu8\" }\n"), repo).load()
		expect78(t, err, "host-only key")
	}
}
