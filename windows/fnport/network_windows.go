package main

import (
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
	"time"
)

func networkSignature(index uint32) string {
	if index == 0 {
		return ""
	}
	id, err := winipcfg.LUIDFromIndex(index)
	if err != nil {
		return ""
	}
	row, err := id.Interface()
	if err != nil {
		return ""
	}
	return fmt.Sprint(row.NetworkGUID)
}
func currentNetwork(adapter string) string {
	if adapter != "" {
		info, err := physical(adapter)
		if err != nil {
			return ""
		}
		return networkID(info)
	}
	return networkID(defaultUplink())
}

// Only consider connected IPv4 default routes, never VPN /1s, game
// prefixes or a local subnet. Keep metric addition wide and ties stable.
func preferUplink(i wnet.IfaceInfo, metric uint64, best wnet.IfaceInfo, cost uint64) bool {
	return i.Index != 0 && i.Addr.Is4() && i.Addr.IsGlobalUnicast() && !i.Tunnel && !wnet.IsAppAdapter(i.Alias) &&
		(best.Index == 0 || metric < cost || metric == cost && i.Index < best.Index)
}

func defaultUplink() wnet.IfaceInfo {
	routes, err := winipcfg.GetIPForwardTable2(windows.AF_INET)
	if err != nil {
		return wnet.IfaceInfo{}
	}
	var best wnet.IfaceInfo
	var cost uint64
	interfaces := wnet.Interfaces()
	for _, r := range routes {
		if r.DestinationPrefix.PrefixLength != 0 || r.Loopback {
			continue
		}
		for _, i := range interfaces {
			if i.Index != r.InterfaceIndex || i.Tunnel || wnet.IsAppAdapter(i.Alias) {
				continue
			}
			ip, err := r.InterfaceLUID.IPInterface(windows.AF_INET)
			if err != nil || !ip.Connected {
				continue
			}
			metric := uint64(ip.Metric) + uint64(r.Metric)
			if preferUplink(i, metric, best, cost) {
				best, cost = i, metric
			}
		}
	}
	return best
}
func (c *controller) changedNetwork() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st == stateOn && c.networkChanged
}
func (c *controller) watchNetwork(e *engine, adapter string, stop <-chan struct{}) {
	if e.sessionNetwork == "" {
		return
	}
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	previous := ""
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			next := currentNetwork(adapter)
			if next != "" && previous == next {
				c.mu.Lock()
				if c.eng != e || c.st != stateOn {
					c.mu.Unlock()
					return
				}
				changed := next != e.sessionNetwork
				if c.networkChanged != changed {
					c.networkChanged = changed
					c.retryArmed = false
					changes.Add(1)
				}
				c.mu.Unlock()
			}
			previous = next
		}
	}
}
