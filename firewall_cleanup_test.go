package main

import (
	"errors"
	"strings"
	"testing"
)

func TestRemoveFirewallJumpRetriesAndPreservesOtherRules(t *testing.T) {
	j := jump{"filter", "FORWARD", "VPNPANEL-FWD"}
	var count = 2
	chain := true
	firstDelete := true
	command := func(args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "-S":
			out := "-P FORWARD DROP\n-N DOCKER-FORWARD\n-A FORWARD -j DOCKER-FORWARD\n"
			if chain {
				out += "-N VPNPANEL-FWD\n" + strings.Repeat("-A FORWARD -j VPNPANEL-FWD\n", count)
			}
			return out, nil
		case "-D FORWARD -j VPNPANEL-FWD":
			if firstDelete {
				firstDelete = false
				return "", errors.New("transient firewall error")
			}
			count--
		case "-F VPNPANEL-FWD":
		case "-X VPNPANEL-FWD":
			if count != 0 {
				return "", errors.New("chain still referenced")
			}
			chain = false
		default:
			t.Fatalf("unexpected firewall operation: %v", args)
		}
		return "", nil
	}
	if err := removeFirewallJump(j, command); err != nil {
		t.Fatal(err)
	}
	if chain || count != 0 || firstDelete {
		t.Fatal("cleanup did not verify removal after transient failure")
	}
	if err := removeFirewallJump(j, command); err != nil {
		t.Fatalf("cleanup must be idempotent: %v", err)
	}
}

func TestRemoveFirewallJumpReportsStaleChain(t *testing.T) {
	j := jump{"filter", "FORWARD", "VPNPANEL-FWD"}
	command := func(args ...string) (string, error) {
		if len(args) == 1 && args[0] == "-S" {
			return "-N VPNPANEL-FWD\n-A FORWARD -j VPNPANEL-FWD\n", nil
		}
		return "", errors.New("persistent firewall failure")
	}
	if err := removeFirewallJump(j, command); err == nil {
		t.Fatal("cleanup falsely reported success with leftover rules")
	}
}
