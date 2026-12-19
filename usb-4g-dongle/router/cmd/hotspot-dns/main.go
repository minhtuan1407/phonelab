package main

import (
	"fmt"
	"homelab/ufi-router/internal/control"
	"os"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "hotspot-dns accepts no arguments")
		os.Exit(1)
	}
	if err := control.PrepareHotspotDNS("/"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
