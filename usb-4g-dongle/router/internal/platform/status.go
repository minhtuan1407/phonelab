package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type CPU struct {
	Cores       int      `json:"cores,omitempty"`
	BusyPercent *float64 `json:"busy_percent"`
}
type SystemInfo struct {
	Hostname     string `json:"hostname,omitempty"`
	Kernel       string `json:"kernel,omitempty"`
	Distribution string `json:"distribution,omitempty"`
	Architecture string `json:"architecture"`
}
type Memory struct {
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
	SwapTotalBytes uint64 `json:"swap_total_bytes"`
	SwapFreeBytes  uint64 `json:"swap_free_bytes"`
}
type Storage struct {
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
	UsedBytes      uint64 `json:"used_bytes"`
}
type Counters struct {
	RXBytes uint64 `json:"rx_bytes"`
	TXBytes uint64 `json:"tx_bytes"`
}
type Traffic struct {
	WiFi     *Counters `json:"wifi"`
	USB      *Counters `json:"usb"`
	Cellular *Counters `json:"cellular"`
}
type WiFiStatus struct {
	State         string   `json:"state"`
	SSID          string   `json:"ssid,omitempty"`
	Channel       *int     `json:"channel"`
	Mode          string   `json:"mode,omitempty"`
	IPv4Addresses []string `json:"ipv4_addresses,omitempty"`
}
type CellularStatus struct {
	State          string   `json:"state"`
	Registration   string   `json:"registration"`
	DataConnected  *bool    `json:"data_connected"`
	Internet       string   `json:"internet"`
	Operator       string   `json:"operator,omitempty"`
	Firmware       string   `json:"firmware,omitempty"`
	Technologies   []string `json:"technologies"`
	SignalQuality  *int     `json:"signal_quality"`
	SignalRecent   bool     `json:"signal_recent"`
	UnlockRequired string   `json:"unlock_required,omitempty"`
}
type Client struct {
	MAC        string `json:"mac"`
	IP         string `json:"ip,omitempty"`
	Hostname   string `json:"hostname,omitempty"`
	SignalDBM  *int   `json:"signal_dbm"`
	Authorized *bool  `json:"authorized"`
}
type Snapshot struct {
	System        SystemInfo        `json:"system"`
	ObservedAt    time.Time         `json:"observed_at"`
	AgeSeconds    float64           `json:"age_seconds"`
	Stale         bool              `json:"stale"`
	BootID        string            `json:"boot_id"`
	UptimeSeconds *float64          `json:"uptime_seconds"`
	ClockSynced   bool              `json:"clock_synced"`
	CPU           CPU               `json:"cpu"`
	Memory        *Memory           `json:"memory"`
	Storage       *Storage          `json:"storage"`
	TemperatureC  *float64          `json:"temperature_c"`
	WiFi          WiFiStatus        `json:"wifi"`
	Cellular      CellularStatus    `json:"cellular"`
	Clients       []Client          `json:"clients"`
	Traffic       Traffic           `json:"traffic"`
	Unavailable   map[string]string `json:"unavailable"`
}

func (s Snapshot) WithAge(now time.Time) Snapshot {
	age := now.Sub(s.ObservedAt).Seconds()
	s.AgeSeconds = math.Max(0, age)
	s.Stale = age < 0 || age > 15
	return s
}

type StatusRunner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

// A Collector belongs to one sampling goroutine. Published snapshots are
// immutable; API handlers receive copies without running new system commands.
type Collector struct {
	Root                string
	Runner              StatusRunner
	Now                 func() time.Time
	ClockSynced         func() bool
	lastTotal, lastIdle uint64
	cpuPrimed           bool
}

func NewCollector(root string, runner StatusRunner) *Collector {
	return &Collector{Root: root, Runner: runner, Now: time.Now, ClockSynced: NewHostServices(root, runner).ClockSynced}
}

func (c *Collector) read(path string, limit int) (string, error) {
	f, err := os.Open(filepath.Join(c.Root, path))
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if err != nil || len(data) > limit {
		return "", errors.New("observation_unavailable")
	}
	return string(data), nil
}
func number(s string) (uint64, error) { return strconv.ParseUint(strings.TrimSpace(s), 10, 64) }

func (c *Collector) Collect(ctx context.Context) Snapshot {
	s := Snapshot{ObservedAt: c.Now(), WiFi: WiFiStatus{State: "unknown"}, Cellular: CellularStatus{State: "unknown", Registration: "unknown", Internet: "not_tested"}, Unavailable: map[string]string{}}
	s.System.Architecture = runtime.GOARCH
	if value, err := c.read("etc/hostname", 256); err == nil {
		s.System.Hostname = strings.TrimSpace(value)
	}
	if value, err := c.read("proc/sys/kernel/osrelease", 256); err == nil {
		s.System.Kernel = strings.TrimSpace(value)
	}
	value, releaseErr := c.read("etc/os-release", 8192)
	if releaseErr != nil {
		value, releaseErr = c.read("usr/lib/os-release", 8192)
	}
	if releaseErr == nil {
		for _, line := range strings.Split(value, "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				raw := strings.TrimPrefix(line, "PRETTY_NAME=")
				if unquoted, e := strconv.Unquote(raw); e == nil {
					s.System.Distribution = unquoted
				} else {
					s.System.Distribution = strings.Trim(raw, "'")
				}
			}
		}
	}
	if text, err := c.read("proc/sys/kernel/random/boot_id", 128); err == nil {
		s.BootID = strings.TrimSpace(text)
	} else {
		s.Unavailable["boot_id"] = "read_failed"
	}
	if text, err := c.read("proc/uptime", 256); err == nil {
		fields := strings.Fields(text)
		if len(fields) > 0 {
			if value, e := strconv.ParseFloat(fields[0], 64); e == nil && value >= 0 && !math.IsInf(value, 0) && !math.IsNaN(value) {
				s.UptimeSeconds = &value
			}
		}
	}
	if s.UptimeSeconds == nil {
		s.Unavailable["uptime"] = "read_failed"
	}
	if c.ClockSynced != nil {
		s.ClockSynced = c.ClockSynced()
	}
	c.cpu(&s)
	c.memory(&s)
	c.storage(&s)
	c.temperature(&s)
	s.Traffic = Traffic{WiFi: c.counters("wlan0"), USB: c.counters("usb0"), Cellular: c.wwanCounters()}
	if data, err := c.Runner.Run(ctx, "/usr/bin/nmcli", "-t", "-f", "DEVICE,TYPE,STATE,CONNECTION", "device", "status"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.SplitN(line, ":", 4)
			if len(fields) < 3 {
				continue
			}
			if fields[0] == "wlan0" {
				s.WiFi.State = fields[2]
			}
			if fields[1] == "gsm" {
				state := fields[2]
				if state == "connected" || state == "connected (externally)" {
					value := true
					s.Cellular.DataConnected = &value
				} else if state == "disconnected" || state == "unavailable" || state == "unmanaged" || state == "failed" || state == "deactivating" || strings.HasPrefix(state, "connecting (") {
					value := false
					s.Cellular.DataConnected = &value
				}
			}
		}
	} else {
		s.Unavailable["network"] = "controller_unavailable"
	}
	if s.WiFi.State == "unknown" {
		s.Unavailable["wifi"] = "state_unavailable"
	}
	if s.Cellular.DataConnected == nil {
		s.Unavailable["cellular_data"] = "state_unavailable"
	}
	c.modem(ctx, &s)
	c.wifiInfo(ctx, &s)
	c.wifiAddresses(ctx, &s)
	c.clients(ctx, &s)
	return s
}

func (c *Collector) cpu(s *Snapshot) {
	if text, err := c.read("sys/devices/system/cpu/online", 2048); err == nil {
		valid := true
		cores := 0
		for _, part := range strings.Split(strings.TrimSpace(text), ",") {
			ends := strings.Split(part, "-")
			first, e := strconv.Atoi(ends[0])
			if e != nil || first < 0 {
				valid = false
				break
			}
			last := first
			if len(ends) == 2 {
				last, e = strconv.Atoi(ends[1])
			}
			if e != nil || len(ends) > 2 || last < first || last > 255 {
				valid = false
				break
			}
			cores += last - first + 1
		}
		if valid && cores > 0 && cores <= 256 {
			s.CPU.Cores = cores
		}
	}
	if s.CPU.Cores == 0 {
		s.Unavailable["cpu_cores"] = "read_failed"
	}
	text, err := c.read("proc/stat", 65536)
	if err != nil {
		s.Unavailable["cpu_load"] = "read_failed"
		return
	}
	fields := strings.Fields(strings.SplitN(text, "\n", 2)[0])
	if len(fields) < 9 || fields[0] != "cpu" {
		s.Unavailable["cpu_load"] = "invalid_counter"
		return
	}
	var total, idle uint64
	for i := 1; i <= 8; i++ {
		value, e := number(fields[i])
		if e != nil || total+value < total {
			s.Unavailable["cpu_load"] = "invalid_counter"
			return
		}
		total += value
		if i == 4 || i == 5 {
			idle += value
		}
	}
	if c.cpuPrimed && total > c.lastTotal && idle >= c.lastIdle {
		busy := 100 * (1 - float64(idle-c.lastIdle)/float64(total-c.lastTotal))
		if busy >= 0 && busy <= 100 {
			s.CPU.BusyPercent = &busy
		}
	}
	c.lastTotal = total
	c.lastIdle = idle
	c.cpuPrimed = true
}

func (c *Collector) memory(s *Snapshot) {
	text, err := c.read("proc/meminfo", 16384)
	if err != nil {
		s.Unavailable["memory"] = "read_failed"
		return
	}
	values := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[2] == "kB" {
			value, e := number(fields[1])
			if e == nil && value <= math.MaxUint64/1024 {
				values[strings.TrimSuffix(fields[0], ":")] = value * 1024
			}
		}
	}
	total, tok := values["MemTotal"]
	available, aok := values["MemAvailable"]
	if !tok || !aok || total == 0 || available > total {
		s.Unavailable["memory"] = "invalid_counter"
		return
	}
	s.Memory = &Memory{TotalBytes: total, AvailableBytes: available, SwapTotalBytes: values["SwapTotal"], SwapFreeBytes: values["SwapFree"]}
}

func (c *Collector) storage(s *Snapshot) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(c.Root, &fs); err != nil || fs.Bsize <= 0 || fs.Bfree > fs.Blocks || fs.Bavail > fs.Blocks {
		s.Unavailable["storage"] = "read_failed"
		return
	}
	s.Storage = &Storage{TotalBytes: fs.Blocks * uint64(fs.Bsize), AvailableBytes: fs.Bavail * uint64(fs.Bsize), UsedBytes: (fs.Blocks - fs.Bfree) * uint64(fs.Bsize)}
}

func (c *Collector) temperature(s *Snapshot) {
	for i := 0; i < 16; i++ {
		text, err := c.read(filepath.Join("sys/class/thermal", "thermal_zone"+strconv.Itoa(i), "temp"), 128)
		if err != nil {
			continue
		}
		value, e := strconv.ParseFloat(strings.TrimSpace(text), 64)
		value /= 1000
		if e == nil && value > -40 && value < 150 && (s.TemperatureC == nil || value > *s.TemperatureC) {
			v := value
			s.TemperatureC = &v
		}
	}
	if s.TemperatureC == nil {
		s.Unavailable["temperature"] = "sensor_unavailable"
	}
}

func (c *Collector) counters(iface string) *Counters {
	rx, err := c.read("sys/class/net/"+iface+"/statistics/rx_bytes", 128)
	if err != nil {
		return nil
	}
	tx, err := c.read("sys/class/net/"+iface+"/statistics/tx_bytes", 128)
	if err != nil {
		return nil
	}
	r, e := number(rx)
	if e != nil {
		return nil
	}
	t, e := number(tx)
	if e != nil {
		return nil
	}
	return &Counters{RXBytes: r, TXBytes: t}
}

var wwanName = regexp.MustCompile(`^wwan[0-9]+$`)

func (c *Collector) wwanCounters() *Counters {
	entries, err := os.ReadDir(filepath.Join(c.Root, "sys/class/net"))
	if err != nil {
		return nil
	}
	var sum *Counters
	for _, entry := range entries {
		if !wwanName.MatchString(entry.Name()) {
			continue
		}
		value := c.counters(entry.Name())
		if value == nil {
			continue
		}
		if sum == nil {
			sum = &Counters{}
		}
		sum.RXBytes += value.RXBytes
		sum.TXBytes += value.TXBytes
	}
	return sum
}

type modemReport struct {
	Modem struct {
		Generic struct {
			State          string   `json:"state"`
			Revision       string   `json:"revision"`
			UnlockRequired string   `json:"unlock-required"`
			Technologies   []string `json:"access-technologies"`
			Signal         struct {
				Value  any `json:"value"`
				Recent any `json:"recent"`
			} `json:"signal-quality"`
		} `json:"generic"`
		GPP struct {
			Registration string `json:"registration-state"`
			Operator     string `json:"operator-name"`
		} `json:"3gpp"`
	} `json:"modem"`
}

func (c *Collector) modem(ctx context.Context, s *Snapshot) {
	data, err := c.Runner.Run(ctx, "/usr/bin/mmcli", "-m", "any", "--output-json")
	if err != nil {
		s.Unavailable["modem"] = "modem_unavailable"
		return
	}
	var m modemReport
	if json.Unmarshal(data, &m) != nil || m.Modem.Generic.State == "" {
		s.Unavailable["modem"] = "invalid_modem_report"
		return
	}
	g, p := m.Modem.Generic, m.Modem.GPP
	s.Cellular.State = g.State
	s.Cellular.Registration = p.Registration
	s.Cellular.Operator = p.Operator
	s.Cellular.Firmware = g.Revision
	s.Cellular.UnlockRequired = g.UnlockRequired
	s.Cellular.Technologies = g.Technologies
	var quality int
	valid := false
	switch value := g.Signal.Value.(type) {
	case string:
		quality, err = strconv.Atoi(value)
		valid = err == nil
	case float64:
		quality = int(value)
		valid = float64(quality) == value
	}
	if valid && quality >= 0 && quality <= 100 {
		s.Cellular.SignalQuality = &quality
	}
	s.Cellular.SignalRecent = g.Signal.Recent == true || g.Signal.Recent == "yes"
}

func (c *Collector) wifiInfo(ctx context.Context, s *Snapshot) {
	data, err := c.Runner.Run(ctx, "/usr/sbin/iw", "dev", "wlan0", "info")
	if err != nil {
		s.Unavailable["wifi_radio"] = "driver_unavailable"
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimLeft(line, " \t")
		if strings.HasPrefix(line, "ssid ") {
			s.WiFi.SSID = strings.TrimPrefix(line, "ssid ")
		}
		if strings.HasPrefix(line, "type ") {
			s.WiFi.Mode = strings.TrimPrefix(line, "type ")
		}
		if strings.HasPrefix(line, "channel ") {
			f := strings.Fields(line)
			if len(f) > 1 {
				n, e := strconv.Atoi(f[1])
				if e == nil && n > 0 && n <= 196 {
					s.WiFi.Channel = &n
				}
			}
		}
	}
}

func (c *Collector) clients(ctx context.Context, s *Snapshot) {
	if s.WiFi.Mode == "managed" {
		s.Clients = []Client{}
		return
	}
	data, err := c.Runner.Run(ctx, "/usr/sbin/iw", "dev", "wlan0", "station", "dump")
	if err != nil {
		s.Unavailable["clients"] = "driver_unavailable"
		return
	}
	s.Clients = []Client{}
	var current *Client
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "Station" && len(fields) > 1 {
			current = nil
			mac, e := net.ParseMAC(fields[1])
			if e != nil || len(mac) != 6 {
				continue
			}
			if len(s.Clients) >= 64 {
				s.Unavailable["clients_more"] = "result_limited"
				break
			}
			s.Clients = append(s.Clients, Client{MAC: mac.String()})
			current = &s.Clients[len(s.Clients)-1]
			continue
		}
		if current == nil {
			continue
		}
		if fields[0] == "signal:" && len(fields) > 1 {
			value, e := strconv.Atoi(fields[1])
			if e == nil && value >= -150 && value <= 0 {
				current.SignalDBM = &value
			}
		}
		if fields[0] == "authorized:" && len(fields) > 1 {
			if fields[1] == "yes" || fields[1] == "no" {
				value := fields[1] == "yes"
				current.Authorized = &value
			}
		}
	}
	leases, err := c.read("var/lib/NetworkManager/dnsmasq-wlan0.leases", 65536)
	if err != nil {
		return
	}
	_, subnet, _ := net.ParseCIDR("192.168.72.0/24")
	for _, line := range strings.Split(leases, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		expiry, e := strconv.ParseInt(f[0], 10, 64)
		if e != nil || expiry < s.ObservedAt.Unix() {
			continue
		}
		ip := net.ParseIP(f[2])
		if ip == nil || !subnet.Contains(ip) {
			continue
		}
		for i := range s.Clients {
			if s.Clients[i].MAC == strings.ToLower(f[1]) {
				s.Clients[i].IP = ip.String()
				if f[3] != "*" && len(f[3]) <= 64 {
					s.Clients[i].Hostname = f[3]
				}
			}
		}
	}
}

func (c *Collector) wifiAddresses(ctx context.Context, s *Snapshot) {
	data, err := c.Runner.Run(ctx, "/usr/bin/nmcli", "-g", "IP4.ADDRESS", "device", "show", "wlan0")
	if err != nil {
		s.Unavailable["wifi_address"] = "controller_unavailable"
		return
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		prefix, e := netip.ParsePrefix(line)
		if e != nil || !prefix.Addr().Is4() || !prefix.Addr().IsGlobalUnicast() || prefix.Addr().IsLinkLocalUnicast() {
			continue
		}
		ip := prefix.Addr().String()
		if seen[ip] {
			continue
		}
		seen[ip] = true
		s.WiFi.IPv4Addresses = append(s.WiFi.IPv4Addresses, ip)
		if len(s.WiFi.IPv4Addresses) == 4 {
			break
		}
	}
}
