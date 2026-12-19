//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

var conflictingBypassProcesses = map[string]string{
	"winws.exe":      "Zapret (winws.exe)",
	"winws2.exe":     "Zapret (winws2.exe)",
	"goodbyedpi.exe": "GoodbyeDPI (goodbyedpi.exe)",
	"byedpi.exe":     "ByeDPI (byedpi.exe)",
	"ciadpi.exe":     "ByeDPI (ciadpi.exe)",
	"spoofdpi.exe":   "SpoofDPI (spoofdpi.exe)",
}

var conflictingVPNProcesses = map[string]struct {
	label string
	gui   bool
}{
	"cloudflare warp.exe":      {"Cloudflare WARP", true},
	"warp-svc.exe":             {"Cloudflare WARP (служба)", false},
	"amneziavpn.exe":           {"AmneziaVPN", true},
	"amneziavpn-service.exe":   {"AmneziaVPN (служба)", false},
	"amneziawg.exe":            {"AmneziaWG", true},
	"wireguard.exe":            {"WireGuard", true},
	"openvpn-gui.exe":          {"OpenVPN GUI", true},
	"openvpn.exe":              {"OpenVPN", false},
	"openvpnserv.exe":          {"OpenVPN (служба)", false},
	"wiresock-client.exe":      {"WireSock", true},
	"wiresock.exe":             {"WireSock", true},
	"hiddify.exe":              {"Hiddify", true},
	"hiddifycli.exe":           {"Hiddify", false},
	"hiddifyservice.exe":       {"Hiddify (служба)", false},
	"nekoray.exe":              {"NekoRay", true},
	"nekoray_core.exe":         {"NekoRay", false},
	"nekobox.exe":              {"NekoBox", true},
	"nekobox_core.exe":         {"NekoBox", false},
	"v2rayn.exe":               {"v2rayN", true},
	"xray.exe":                 {"Xray", false},
	"v2ray.exe":                {"V2Ray", false},
	"sing-box.exe":             {"sing-box", false},
	"clash verge.exe":          {"Clash Verge", true},
	"clash-verge.exe":          {"Clash Verge", true},
	"clash.exe":                {"Clash", false},
	"clash-meta.exe":           {"Clash Meta", false},
	"mihomo.exe":               {"Mihomo", false},
	"mihomo-windows-amd64.exe": {"Mihomo", false},
	"flclash.exe":              {"FlClash", true},
	"flclashcore.exe":          {"FlClash", false},
	"throne.exe":               {"Throne", true},
	"happ.exe":                 {"Happ", true},
	"happ-desktop.exe":         {"Happ", true},
	"outline.exe":              {"Outline", true},
	"planetvpn.exe":            {"Planet VPN", true},
	"protonvpn.exe":            {"Proton VPN", true},
	"protonvpn.client.exe":     {"Proton VPN", true},
	"mullvad-gui.exe":          {"Mullvad VPN", true},
	"mullvad-daemon.exe":       {"Mullvad VPN (служба)", false},
	"adguardvpn.exe":           {"AdGuard VPN", true},
	"windscribe.exe":           {"Windscribe", true},
	"exitlag.exe":              {"ExitLag", true},
	"radminvpn.exe":            {"Radmin VPN", true},
	"rvcontrolsvc.exe":         {"Radmin VPN (служба)", false},
	"zerotier_desktop_ui.exe":  {"ZeroTier", true},
	"zerotier-one_x64.exe":     {"ZeroTier (служба)", false},
	"tun2socks.exe":            {"tun2socks", false},
}

var (
	wininet                 = windows.NewLazySystemDLL("wininet.dll")
	pInternetSetOptionW     = wininet.NewProc("InternetSetOptionW")
	pEnumWindows            = user32.NewProc("EnumWindows")
	pGetWindowThreadProcess = user32.NewProc("GetWindowThreadProcessId")
	closeWinMu              sync.Mutex
	closeTargetPIDs         map[uint32]bool
	enumCloseWindowCallback = windows.NewCallback(func(hwnd, lParam uintptr) uintptr {
		const wmClose = 0x0010
		var pid uint32
		pGetWindowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != 0 && closeTargetPIDs[pid] {
			pPostMessageW.Call(hwnd, wmClose, 0, 0)
		}
		return 1
	})
)

func cleanConflict(opts cleanupOptions) conflictCleanupReport {
	if current := networkConflictFor(opts.adapter); current != opts.target || current == "" {
		return conflictCleanupReport{Remaining: current}
	}
	if specificConflict(opts.target) != "" {
		return cleanSpecificConflict(opts)
	}
	if strings.Contains(opts.target, "прокси") && !strings.HasPrefix(opts.target, "ВПН") {
		err := setSystemProxyEnabled(false)
		r := conflictCleanupReport{Remaining: networkConflictFor(opts.adapter), Err: err, ProxyChanged: err == nil}
		if err == nil {
			r.Closed = []string{"системный прокси Windows"}
		}
		return r
	}
	var closed []string
	seenClosed := map[string]bool{}
	addClosed := func(label string) {
		if label != "" && !seenClosed[label] {
			seenClosed[label] = true
			closed = append(closed, label)
		}
	}

	foreignTunnel := activeForeignTunnel()
	isVPN := strings.HasPrefix(opts.target, "ВПН «")

	bypassStopped := false
	if opts.services && !isVPN {
		for _, svcName := range []string{"zapret", "zapret1", "zapret2", "winws", "GoodbyeDPI", "ByeDPI"} {
			if stopWindowsService(svcName) {
				bypassStopped = true
				addClosed("служба " + svcName)
			}
		}
	}
	if opts.services && isVPN && foreignTunnel != "" {
		vpnServices := []string{
			"CloudflareWARP",
			"AmneziaVPN-service",
			"AmneziaWG",
			"WireGuardManager",
			"OpenVPNService",
			"OpenVPNServiceInteractive",
			"wiresock-client-service",
			"ProtonVPN Service",
			"ProtonVPN WireGuard",
			"OutlineService",
			"PlanetVPNService",
			"MullvadVPN",
			"AdGuard VPN Service",
			"WindscribeService",
			"ExitLagService",
			"RvControlSvc",
			"ZeroTierOneService",
			"WireGuardTunnel$" + foreignTunnel,
			"AmneziaWG$" + foreignTunnel,
		}
		for _, svcName := range vpnServices {
			if stopWindowsService(svcName) {
				addClosed("служба " + svcName)
			}
		}
	}

	selfPID := uint32(os.Getpid())
	selfDir := appDir()
	guiTargets := map[uint32]string{}
	daemonTargets := map[uint32]string{}
	snap := listConflictProcesses(selfPID, selfDir)
	for pid, exe := range snap {
		base := strings.ToLower(filepath.Base(exe))
		if label, ok := conflictingBypassProcesses[base]; ok && !isVPN && strings.Contains(opts.target, strings.Split(label, " ")[0]) {
			daemonTargets[pid] = label
			continue
		}
		if isVPN && foreignTunnel != "" {
			if info, ok := conflictingVPNProcesses[base]; ok {
				if info.gui {
					guiTargets[pid] = info.label
				} else {
					daemonTargets[pid] = info.label
				}
			}
		}
	}

	if len(guiTargets) > 0 {
		pidSet := make(map[uint32]bool, len(guiTargets))
		for pid := range guiTargets {
			pidSet[pid] = true
		}
		postCloseToPIDs(pidSet)
		deadline := time.Now().Add(700 * time.Millisecond)
		for time.Now().Before(deadline) {
			anyAlive := false
			for pid := range guiTargets {
				if processStillAlive(pid) {
					anyAlive = true
					break
				}
			}
			if !anyAlive {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		for pid, label := range guiTargets {
			if !processStillAlive(pid) || (opts.force && terminateProcessByPID(pid)) {
				addClosed(label)
			}
		}
	}

	for pid, label := range daemonTargets {
		if opts.force && terminateProcessByPID(pid) {
			bypassStopped = bypassStopped || conflictingBypassProcesses[strings.ToLower(filepath.Base(snap[pid]))] != ""
			addClosed(label)
		}
	}

	if opts.services && bypassStopped {
		for _, drv := range []string{"WinDivert", "WinDivert14"} {
			if stopWindowsService(drv) {
				addClosed("драйвер " + drv)
			}
		}
	}

	remaining := networkConflictFor(opts.adapter)
	if remaining != "" {
		waitDur := 2500 * time.Millisecond
		if len(closed) > 0 {
			waitDur = 3500 * time.Millisecond
		}
		deadline := time.Now().Add(waitDur)
		for time.Now().Before(deadline) {
			time.Sleep(250 * time.Millisecond)
			if remaining = networkConflictFor(opts.adapter); remaining == "" {
				break
			}
		}
	}
	var retErr error
	if remaining != "" && opts.services && !wnet.IsElevated() {
		retErr = errors.New("нужны права администратора для остановки службы")
	}
	if len(closed) > 0 {
		logf("автонастройка: остановлены конфликты (%s)", strings.Join(closed, ", "))
	}
	return conflictCleanupReport{Closed: closed, Remaining: remaining, Err: retErr}
}

func postCloseToPIDs(pids map[uint32]bool) {
	closeWinMu.Lock()
	closeTargetPIDs = pids
	pEnumWindows.Call(enumCloseWindowCallback, 0)
	closeTargetPIDs = nil
	closeWinMu.Unlock()
}

func stopWindowsService(name string) bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return false
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil || st.State == svc.Stopped {
		return false
	}
	if _, err := s.Control(svc.Stop); err != nil {
		return false
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		cur, err := s.Query()
		if err != nil || cur.State == svc.Stopped {
			return true
		}
	}
	return false
}

func listConflictProcesses(selfPID uint32, selfDir string) map[uint32]string {
	out := map[uint32]string{}
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(h)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	err = windows.Process32First(h, &entry)
	for err == nil {
		pid := entry.ProcessID
		exe := windows.UTF16ToString(entry.ExeFile[:])
		if pid != 0 && pid != selfPID {
			full := fullProcessPath(pid)
			if full == "" {
				full = exe
			}
			if !shouldSkipConflictProcess(pid, selfPID, full, selfDir) {
				out[pid] = full
			}
		}
		err = windows.Process32Next(h, &entry)
	}
	_ = wnet.Interfaces
	return out
}

func fullProcessPath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	b := make([]uint16, 32768)
	n := uint32(len(b))
	if err := windows.QueryFullProcessImageName(h, 0, &b[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(b[:n])
}

func processStillAlive(pid uint32) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

func terminateProcessByPID(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 0) == nil
}

func setSystemProxyEnabled(enabled bool) error {
	var flag uint32
	if enabled {
		flag = 1
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetDWordValue("ProxyEnable", flag); err != nil {
		return err
	}
	const (
		internetOptionSettingsChanged = 39
		internetOptionRefresh         = 37
	)
	_, _, _ = pInternetSetOptionW.Call(0, internetOptionSettingsChanged, 0, 0)
	_, _, _ = pInternetSetOptionW.Call(0, internetOptionRefresh, 0, 0)
	return nil
}

func matchesService(target, exe string) bool {
	base := strings.ToLower(filepath.Base(exe))
	switch specificConflict(target) {
	case "Happ":
		return base == "happd.exe"
	case "Zapret":
		return conflictingBypassProcesses[base] == target
	}
	return false
}

// Only stop a service whose running executable matches the selected conflict.
// Never touch shared drivers or change startup settings.
func stopSpecificService(target, adapter string) (bool, error) {
	m, err := mgr.Connect()
	if err != nil {
		return false, err
	}
	defer m.Disconnect()
	names := []string{"HappService"}
	if specificConflict(target) == "Zapret" {
		names = []string{"zapret", "zapret1", "zapret2", "winws", "winws2"}
	}
	for _, name := range names {
		s, err := m.OpenService(name)
		if err != nil {
			if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
				continue
			}
			return false, err
		}
		defer s.Close()
		st, err := s.Query()
		if err != nil {
			return false, err
		}
		if st.ProcessId == 0 || st.State != svc.Running || !matchesService(target, fullProcessPath(st.ProcessId)) {
			continue
		}
		if networkConflictFor(adapter) != target {
			return false, nil
		}
		_, err = s.Control(svc.Stop)
		return err == nil, err
	}
	return false, nil
}

func cleanSpecificConflict(o cleanupOptions) conflictCleanupReport {
	name := specificConflict(o.target)
	var r conflictCleanupReport
	var stopped bool
	var err error
	if o.services {
		stopped, err = stopSpecificService(o.target, o.adapter)
	}
	if err != nil {
		r.Err = errors.New("Windows не разрешила остановить службу")
	}
	if stopped {
		r.Closed = []string{"служба " + name}
	}
	if name == "Zapret" && o.force && !stopped && networkConflictFor(o.adapter) == o.target {
		for pid, exe := range listConflictProcesses(uint32(os.Getpid()), appDir()) {
			if !matchesService(o.target, exe) || !filepath.IsAbs(exe) {
				continue
			}
			h, e := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
			if e != nil {
				continue
			}
			if strings.EqualFold(fullProcessPath(pid), exe) && windows.TerminateProcess(h, 0) == nil {
				r.Closed = append(r.Closed, name)
			}
			windows.CloseHandle(h)
		}
	}
	return waitSpecificConflict(o.target, r, func() string { return networkConflictFor(o.adapter) }, time.Now, time.Sleep)
}
func waitSpecificConflict(target string, r conflictCleanupReport, detect func() string, now func() time.Time, sleep func(time.Duration)) conflictCleanupReport {
	deadline := now().Add(8 * time.Second)
	var clearSince time.Time
	for {
		r.Remaining = detect()
		if r.Remaining == "" {
			if clearSince.IsZero() {
				clearSince = now()
			}
			if now().Sub(clearSince) >= time.Second {
				r.Err = nil
				return r
			}
		} else {
			clearSince = time.Time{}
			if r.Remaining != target || len(r.Closed) == 0 {
				break
			}
		}
		if now().After(deadline) {
			if r.Remaining == "" {
				r.Remaining = target
			}
			break
		}
		sleep(250 * time.Millisecond)
	}
	return r
}

// activeInternetTunnel skips leftover LAN-only virtual adapters (such as an uninstalled
// Radmin VPN stub) that do not carry a default or split-default IPv4 route (/0 or /1).
func activeInternetTunnel() string {
	var tunnels []wnet.IfaceInfo
	for _, i := range wnet.Interfaces() {
		if i.Tunnel && !wnet.IsAppAdapter(i.Alias) {
			tunnels = append(tunnels, i)
		}
	}
	if len(tunnels) == 0 {
		return ""
	}
	routes, err := winipcfg.GetIPForwardTable2(windows.AF_INET)
	if err != nil {
		return tunnels[0].Alias
	}
	defaultIdx := map[uint32]bool{}
	for _, r := range routes {
		if !r.Loopback && r.DestinationPrefix.PrefixLength <= 1 {
			defaultIdx[r.InterfaceIndex] = true
		}
	}
	return pickInternetTunnel(tunnels, defaultIdx)
}

func pickInternetTunnel(tunnels []wnet.IfaceInfo, defaultIdx map[uint32]bool) string {
	for _, i := range tunnels {
		if defaultIdx[i.Index] {
			return i.Alias
		}
	}
	return ""
}
