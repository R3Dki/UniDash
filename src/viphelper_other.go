//go:build !linux

package unidash

import "log"

// vipHelperCmd: the floating address (vip.go) is Linux only.
func vipHelperCmd([]string) {
	log.Fatal("unidash vip-helper runs on Linux only: elsewhere, put a load balancer or keepalived in front (docs/cluster.md)")
}
