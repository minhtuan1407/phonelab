package platform

import (
	"strings"
	"testing"
)

func TestWiFiManagementRulesContainOnlyValidatedLocalAddresses(t *testing.T) {
	got, err := WiFiManagementRules([]string{"192.0.2.44/24", "fe80::1/64", "192.0.2.44/24"})
	if err != nil || string(got) != "flush set inet ufi_management wifi_ipv4\nadd element inet ufi_management wifi_ipv4 { 192.0.2.44 }\n" {
		t.Fatal("unexpected local-address transaction", string(got), err)
	}
	for _, bad := range []string{"192.0.2.44/24\nflush ruleset", "127.0.0.1/8", "169.254.1.2/16", "0.0.0.0/0"} {
		if data, err := WiFiManagementRules([]string{bad}); err == nil || len(data) > 0 {
			t.Fatal("unsafe local-address input accepted")
		}
	}
	if data, err := WiFiManagementRules(nil); err != nil || strings.Contains(string(data), "add element") {
		t.Fatal("down event retained an address")
	}
}
