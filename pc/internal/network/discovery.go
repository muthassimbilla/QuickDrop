package network

import (
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"
)

type PeerBeacon struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	DeviceType string `json:"device_type"`
	Port       int    `json:"port"`
	IP         string `json:"ip,omitempty"`
	LastSeen   int64  `json:"last_seen,omitempty"`
}

type DiscoveryService struct {
	mu           sync.RWMutex
	self         PeerBeacon
	discoverPort int
	peers        map[string]PeerBeacon
	stopCh       chan struct{}
	OnPeerUpdate func(PeerBeacon)
}

func NewDiscoveryService(deviceID, deviceName string, httpPort, discoveryPort int) *DiscoveryService {
	return &DiscoveryService{
		self: PeerBeacon{
			DeviceID:   deviceID,
			DeviceName: deviceName,
			DeviceType: "pc",
			Port:       httpPort,
		},
		discoverPort: discoveryPort,
		peers:        make(map[string]PeerBeacon),
		stopCh:       make(chan struct{}),
	}
}

func GetLocalIPs() []string {
	var ips []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, ip4.String())
		}
	}
	return ips
}

func (d *DiscoveryService) Start() {
	go d.listenLoop()
	go d.broadcastLoop()
}

func (d *DiscoveryService) Stop() {
	select {
	case <-d.stopCh:
	default:
		close(d.stopCh)
	}
}

func (d *DiscoveryService) listenLoop() {
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: d.discoverPort}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return
	}
	defer conn.Close()

	buf := make([]byte, 2048)
	for {
		select {
		case <-d.stopCh:
			return
		default:
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, remoteAddr, err := conn.ReadFromUDP(buf)
			if err != nil {
				continue
			}
			var b PeerBeacon
			if err := json.Unmarshal(buf[:n], &b); err != nil {
				continue
			}
			if b.DeviceID == "" || b.DeviceID == d.self.DeviceID {
				continue
			}
			b.IP = remoteAddr.IP.String()
			b.LastSeen = time.Now().Unix()

			d.mu.Lock()
			prev, existed := d.peers[b.DeviceID]
			d.peers[b.DeviceID] = b
			cb := d.OnPeerUpdate
			d.mu.Unlock()
			if cb != nil && (!existed || prev.IP != b.IP || prev.Port != b.Port) {
				go cb(b)
			}
		}
	}
}

func (d *DiscoveryService) broadcastLoop() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	payload, _ := json.Marshal(d.self)

	sendTo := func(ip net.IP) {
		dst := &net.UDPAddr{IP: ip, Port: d.discoverPort}
		conn, err := net.DialUDP("udp4", nil, dst)
		if err != nil {
			return
		}
		_, _ = conn.Write(payload)
		_ = conn.Close()
	}

	send := func() {
		sendTo(net.IPv4bcast)
		seen := map[string]bool{"255.255.255.255": true}
		ifaces, err := net.Interfaces()
		if err != nil {
			return
		}
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || len(ipNet.Mask) != 4 {
					continue
				}
				bcast := make(net.IP, 4)
				for i := 0; i < 4; i++ {
					bcast[i] = ip4[i] | ^ipNet.Mask[i]
				}
				key := bcast.String()
				if !seen[key] {
					seen[key] = true
					sendTo(bcast)
				}
			}
		}
	}

	send()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			send()
		}
	}
}

func (d *DiscoveryService) MarkPeerSeen(deviceID, name, deviceType, ip string, port int) {
	if deviceID == "" || ip == "" {
		return
	}
	if port <= 0 {
		port = 53317
	}
	d.mu.Lock()
	prev := d.peers[deviceID]
	if name == "" {
		name = prev.DeviceName
	}
	if deviceType == "" {
		deviceType = prev.DeviceType
		if deviceType == "" {
			deviceType = "phone"
		}
	}
	d.peers[deviceID] = PeerBeacon{
		DeviceID:   deviceID,
		DeviceName: name,
		DeviceType: deviceType,
		Port:       port,
		IP:         ip,
		LastSeen:   time.Now().Unix(),
	}
	d.mu.Unlock()
}

func (d *DiscoveryService) RemovePeer(deviceID string) {
	if deviceID == "" {
		return
	}
	d.mu.Lock()
	delete(d.peers, deviceID)
	d.mu.Unlock()
}

func (d *DiscoveryService) OnlinePeers() map[string]PeerBeacon {
	d.mu.RLock()
	defer d.mu.RUnlock()
	now := time.Now().Unix()
	out := make(map[string]PeerBeacon)
	for id, p := range d.peers {
		if now-p.LastSeen <= 25 {
			out[id] = p
		}
	}
	return out
}

func (d *DiscoveryService) ResolvePeerAddr(deviceID string, fallbackIP string, fallbackPort int) (string, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if p, ok := d.peers[deviceID]; ok && time.Now().Unix()-p.LastSeen <= 25 {
		return fmt.Sprintf("http://%s:%d", p.IP, p.Port), true
	}
	if fallbackIP != "" && fallbackPort > 0 {
		host := fallbackIP
		if h, _, err := net.SplitHostPort(fallbackIP); err == nil {
			host = h
		}
		return fmt.Sprintf("http://%s:%d", host, fallbackPort), false
	}
	return "", false
}
