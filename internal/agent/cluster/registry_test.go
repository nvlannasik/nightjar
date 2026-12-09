package cluster

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/internal/agent/config"
)

func sqs(n string) config.SQSCluster {
	return config.SQSCluster{Name: n, RequestQueue: "devops-mcp-" + n + "-request.fifo"}
}
func httpc(n string) config.HTTPCluster {
	return config.HTTPCluster{Name: n, URL: "http://10.10.10.105:30300/mcp"}
}

func mustReg(t *testing.T, cfg config.MCP) Registry {
	t.Helper()
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStrictOnlyWhenConfigured(t *testing.T) {
	if mustReg(t, config.MCP{}).Strict {
		t.Fatal("empty is strict")
	}
	if !mustReg(t, config.MCP{LocalCluster: "dev"}).Strict || !mustReg(t, config.MCP{SQSClusters: []config.SQSCluster{sqs("stg")}}).Strict {
		t.Fatal("not strict")
	}
	got := mustReg(t, config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{sqs("stg")}}).Names
	if !reflect.DeepEqual(got, []string{"dev", "stg"}) {
		t.Fatal(got)
	}
}

func TestLocalNameValidated(t *testing.T) {
	for _, cfg := range []config.MCP{
		{LocalCluster: "Dev"},
		{LocalCluster: "stg", SQSClusters: []config.SQSCluster{sqs("stg")}},
		{LocalCluster: "stg", HTTPClusters: []config.HTTPCluster{httpc("stg")}},
	} {
		if _, err := NewRegistry(cfg); err == nil || !strings.Contains(err.Error(), "MCP_LOCAL_CLUSTER") {
			t.Fatalf("%+v: %v", cfg, err)
		}
	}
}

func TestHTTPAndSQSShareOneNameSpace(t *testing.T) {
	r := mustReg(t, config.MCP{LocalCluster: "dev", HTTPClusters: []config.HTTPCluster{httpc("stg")}})
	if !r.Strict || !reflect.DeepEqual(r.Names, []string{"dev", "stg"}) || !reflect.DeepEqual(r.Bridges, []Bridge{{Name: "stg", URL: "http://10.10.10.105:30300/mcp"}}) {
		t.Fatalf("%+v", r)
	}
	r = mustReg(t, config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{sqs("prd")}, HTTPClusters: []config.HTTPCluster{httpc("stg")}})
	if !reflect.DeepEqual(r.Names, []string{"dev", "prd", "stg"}) {
		t.Fatal(r.Names)
	}
	if _, err := NewRegistry(config.MCP{SQSClusters: []config.SQSCluster{sqs("stg")}, HTTPClusters: []config.HTTPCluster{httpc("stg")}}); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatal(err)
	}
}

func TestWithClusterSetsAndNests(t *testing.T) {
	ctx := context.Background()
	if _, _, set := Current(ctx); set {
		t.Fatal("set on a fresh ctx")
	}
	stg, dev := "stg", "dev"
	c := WithCluster(ctx, &stg)
	if n, b, s := Current(c); n != "stg" || !b || !s {
		t.Fatal(n, b, s)
	}
	if n, _, _ := Current(WithCluster(c, &dev)); n != "dev" {
		t.Fatal(n)
	}
	if n, _, _ := Current(c); n != "stg" {
		t.Fatal("nesting leaked")
	}
	if n, b, s := Current(WithCluster(ctx, nil)); n != "" || b || !s {
		t.Fatal("nil is none on purpose", n, b, s)
	}
}

func TestStoredClusterNullIsLocal(t *testing.T) {
	r := mustReg(t, config.MCP{LocalCluster: "dev", SQSClusters: []config.SQSCluster{sqs("stg")}})
	if StoredCluster("", r) != "dev" || StoredCluster("stg", r) != "stg" {
		t.Fatal("stored cluster")
	}
}
