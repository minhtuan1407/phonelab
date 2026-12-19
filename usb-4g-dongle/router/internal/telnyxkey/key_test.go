package telnyxkey

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHelperUsesOnlyPrivateProviderConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider")
	const field = "ZEROCLAW_providers__models__custom__telnyx__api_key="
	for _, item := range []struct {
		body string
		mode os.FileMode
		want string
	}{
		{field + "fixture-key\n", 0600, "fixture-key"},
		{"export " + field + "'fixture.key'\n", 0600, "fixture.key"},
		{field + "fixture\n", 0644, ""},
		{field + "one\n" + field + "two\n", 0600, ""},
		{field + "$(hostname)\n", 0600, ""},
	} {
		if err := os.WriteFile(path, []byte(item.body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, item.mode); err != nil {
			t.Fatal(err)
		}
		if got := Read(path); got != item.want {
			t.Fatal("incorrect optional provider config handling")
		}
	}
	alias := path + "-link"
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	if Read(alias) != "" {
		t.Fatal("followed provider secret symlink")
	}
}
