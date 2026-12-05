package main

import "fmt"

// version is set at build time: -ldflags "-X main.version=...".
var version = "dev"

func main() {
	fmt.Println("nightjar mcp-server", version)
}
