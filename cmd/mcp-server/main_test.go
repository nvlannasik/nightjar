package main

import (
	"context"
	"testing"
)

func TestInClusterRefusesStdio(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("TRANSPORT", "stdio")
	if err := run(context.Background()); err == nil {
		t.Fatal("want an error: stdio in a cluster")
	}
}
