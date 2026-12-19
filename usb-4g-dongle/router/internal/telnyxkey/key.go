package telnyxkey

import (
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
)

var providerKeyValue = regexp.MustCompile(`^[A-Za-z0-9_+/.=-]{1,512}$`)

// Read returns the private ZeroClaw credential assignment at path. An unsafe
// or missing file returns an empty value. The file is never evaluated as shell.
func Read(path string) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(data) > 8192 {
		return ""
	}
	const field = "ZEROCLAW_providers__models__custom__telnyx__api_key="
	var key string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		value, found := strings.CutPrefix(line, field)
		if !found {
			continue
		}
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		if key != "" || !providerKeyValue.MatchString(value) {
			return ""
		}
		key = value
	}
	return key
}
