package plugin

import (
	"docker_network_plugin/state"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-plugins-helpers/network"
	log "github.com/sirupsen/logrus"
	"github.com/vishvananda/netlink"
)

type TransportPort struct {
	Proto int    `json:"Proto"`
	Port  uint16 `json:"Port"`
}

type PortBinding struct {
	Proto    int    `json:"Proto"`
	IP       string `json:"IP"`
	Port     uint16 `json:"Port"`
	HostIP   string `json:"HostIP"`
	HostPort uint16 `json:"HostPort"`
}

const exposedPortsLabel = "com.docker.network.endpoint.exposedports"
const portMapLabel = "com.docker.network.endpoint.portmap"

func extractPorts(req *network.JoinRequest) []TransportPort {
	if req.Options == nil {
		return nil
	}
	portsRaw, ok := req.Options[exposedPortsLabel]
	if !ok {
		return nil
	}

	data, err := json.Marshal(portsRaw)
	if err != nil {
		return nil
	}
	var ports []TransportPort
	if err := json.Unmarshal(data, &ports); err != nil {
		return nil
	}
	return ports
}
func linkExists(name string) (link netlink.Link, exists bool) {
	link, err := netlink.LinkByName(name)
	return link, err == nil
}

func isAttachedToBridge(vethName, bridgeName string) (bool, error) {
	log.Infof("Checking if veth %s is attached to bridge %s", vethName, bridgeName)
	veth, err := netlink.LinkByName(vethName)
	if err != nil {
		return false, err
	}
	bridge, err := netlink.LinkByName(bridgeName)
	if err != nil {
		return false, err
	}
	return veth.Attrs().MasterIndex == bridge.Attrs().Index, nil
}

func extractBandwidthOptions(opts map[string]interface{}) (upload, download string) {
	log.Infof("extractBandwidthOptions() options passed %+v", opts)
	if opts == nil {
		return "", ""
	}
	raw, ok := opts["com.docker.network.generic"]
	if !ok {
		return "", ""
	}

	generic, ok := raw.(map[string]interface{})
	if !ok {
		return "", ""
	}

	if v, ok := generic["upload"].(string); ok && v != "" {
		upload = v
	}
	if v, ok := generic["download"].(string); ok && v != "" {
		download = v
	}
	return
}

func (d *Driver) applyBandwidthWithRetry(endpointID, sandboxKey, upload, download string) error {
	log.Infof("Applying bandwidth limits for endpoint %s: upload=%s download=%s", endpointID[:12], upload, download)
	const maxRetries = 10

	for i := 1; i <= maxRetries; i++ {
		err := d.limiter.ApplyToContainer(sandboxKey, upload, download)
		if err == nil {
			return nil
		}

		log.Warnf("Bandwidth apply retry %d/%d failed for %s: %v", i, maxRetries, endpointID[:12], err)
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("failed to apply bandwidth limits after retries")
}

// resolveJoinConfigs fetches and validates both endpoint and network configs.
func (d *Driver) resolveJoinConfigs(endpointID string) (*state.EndpointConfig, *state.NetworkConfig, error) {
	log.Infof("Resolving configs for endpoint %s", endpointID[:12])
	endpointConfig, ok := d.store.GetEndpoint(endpointID)
	if !ok {
		return nil, nil, fmt.Errorf("endpoint %s not found", endpointID)
	}

	networkConfig, ok := d.store.GetNetwork(endpointConfig.NetworkID)
	if !ok {
		return nil, nil, fmt.Errorf("network %s not found", endpointConfig.NetworkID)
	}

	return endpointConfig, networkConfig, nil
}

// attachSandbox records the sandbox key against the endpoint in the store.
func (d *Driver) attachSandbox(endpointConfig *state.EndpointConfig, sandboxKey string) error {
	log.Infof("Attaching sandbox %s to endpoint %s", sandboxKey, endpointConfig.ID[:12])
	endpointConfig.SandboxKey = sandboxKey
	return d.store.UpdateEndpoint(endpointConfig)
}

func getStringOption(opts map[string]interface{}, key string) string {
	if opts == nil {
		return ""
	}

	val, ok := opts[key]
	if !ok || val == nil {
		return ""
	}

	str, ok := val.(string)
	if !ok {
		return ""
	}

	return str
}

// resolveBandwidthLimits returns the effective upload/download limits,
// falling back to network-level limits when the endpoint has none set.
func resolveBandwidthLimits(endpointConfig *state.EndpointConfig, networkConfig *state.NetworkConfig) (upload, download string) {
	log.Infof("Resolving bandwidth limits for endpoint %s", endpointConfig.ID[:12])

	upload = getStringOption(endpointConfig.Options, "upload_limit")
	if upload == "" {
		if generic, ok := networkConfig.Options["com.docker.network.generic"].(map[string]interface{}); ok {
			if v, ok := generic["upload"].(string); ok {
				upload = v
			}
		}
	}

	download = getStringOption(endpointConfig.Options, "download_limit")
	if download == "" {
		if generic, ok := networkConfig.Options["com.docker.network.generic"].(map[string]interface{}); ok {
			if v, ok := generic["download"].(string); ok {
				download = v
			}
		}
	}
	return upload, download
}

// maybeApplyBandwidth kicks off tc shaping in the background if any limit is set.
func (d *Driver) applyBandwidthWithRetryAsync(endpointID, sandboxKey string, endpointConfig *state.EndpointConfig, networkConfig *state.NetworkConfig) {
	log.Infof("Checking if bandwidth limits need to be applied for endpoint %s", endpointID[:12])
	upload, download := resolveBandwidthLimits(endpointConfig, networkConfig)
	if upload != "" || download != "" {
		go d.applyBandwidthWithRetry(endpointID, sandboxKey, upload, download)
	}
}

// buildJoinResponse constructs the response returned to the daemon.
func buildJoinResponse(endpointID string, endpointConfig *state.EndpointConfig, networkConfig *state.NetworkConfig) *network.JoinResponse {
	log.Infof("Building JoinResponse for endpoint %s", endpointID[:12])
	return &network.JoinResponse{
		InterfaceName: network.InterfaceName{
			SrcName:   endpointConfig.VethGuest,
			DstPrefix: "eth",
		},
		Gateway: networkConfig.Gateway,
	}
}

// createAndAttachVeth creates a veth pair derived from the endpoint ID
// and attaches the host-side interface to the given bridge.
func createAndAttachVeth(endpointID, bridgeName string) (vethHost, vethGuest string, err error) {
	log.Infof("Creating veth pair for endpoint %s on bridge %s", endpointID[:12], bridgeName)
	vethHost  = fmt.Sprintf("veth-d-%s", endpointID[:7]) // veth-d-XXXXXXX = 14 chars (daemon/host side)
	vethGuest = fmt.Sprintf("veth-c-%s", endpointID[:7]) // veth-c-XXXXXXX = 14 chars (container side)

	if err := CreateVethPair(vethHost, vethGuest); err != nil {
		return "", "", err
	}

	if err := AttachToBridge(vethHost, bridgeName); err != nil {
		// Clean up the veth pair to avoid leaking interfaces on the host
		if link, linkErr := netlink.LinkByName(vethHost); linkErr == nil {
			netlink.LinkDel(link)
		}
		return "", "", err
	}

	return vethHost, vethGuest, nil
}

func extractPortMappings(opts map[string]interface{}) []state.PortMapping {
	var mappings []state.PortMapping

	raw, ok := opts["com.docker.network.portmap"]
	if !ok || raw == nil {
		return nil
	}
	entries, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	for _, e := range entries {
		pm, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		containerPortFloat, ok := pm["Port"].(float64)
		if !ok {
			continue
		}
		hostPortFloat, ok := pm["HostPort"].(float64)
		if !ok {
			continue
		}
		proto := "tcp"
		if protoFloat, ok := pm["Proto"].(float64); ok && int(protoFloat) == 17 {
			proto = "udp"
		}
		mappings = append(mappings, state.PortMapping{
			HostPort:      fmt.Sprintf("%d", int(hostPortFloat)),
			ContainerPort: int(containerPortFloat),
			Protocol:      proto,
		})
	}

	return mappings
}

func buildEndpointConfig(req *network.CreateEndpointRequest, networkConfig *state.NetworkConfig, vethHost, vethGuest string) *state.EndpointConfig {

	log.Infof("buildEndpointConfig() req %+v vethHost %s vethGuest %s", req, vethHost, vethGuest)

	upload, download := extractBandwidthOptions(req.Options)

	options := map[string]interface{}{}

	for k, v := range req.Options {
		options[k] = v
	}

	if upload == "" {
		if generic, ok := networkConfig.Options["com.docker.network.generic"].(map[string]interface{}); ok {
			if v, ok := generic["upload"].(string); ok {
				upload = v
			}
		}
	}
	if download == "" {
		if generic, ok := networkConfig.Options["com.docker.network.generic"].(map[string]interface{}); ok {
			if v, ok := generic["download"].(string); ok {
				download = v
			}
		}
	}

	if upload != "" {
		options["upload_limit"] = upload
	}
	if download != "" {
		options["download_limit"] = download
	}

	ipAddress := ""
	if req.Interface != nil {
		ipAddress = req.Interface.Address
	}

	cfg := &state.EndpointConfig{
		ID:        req.EndpointID,
		NetworkID: req.NetworkID,
		VethHost:  vethHost,
		VethGuest: vethGuest,
		IPAddress: ipAddress,
		Options:   options,
	}
	return cfg
}

type networkLimits struct {
	Upload   string
	Download string
}

func extractNetworkBandwidthOptions(options map[string]interface{}) networkLimits {
	log.Infof("extractNetworkBandwidthOptions() options passed %+v", options)
	limits := networkLimits{
		Upload:   "10mbit",
		Download: "10mbit",
	}
	if options == nil {
		return limits
	}
	generic, ok := options["com.docker.network.generic"].(map[string]interface{})
	if !ok {
		return limits
	}
	if upload, ok := generic["upload"].(string); ok {
		limits.Upload = upload
	}
	if download, ok := generic["download"].(string); ok {
		limits.Download = download
	}
	return limits
}

type ipConfig struct {
	Subnet  string
	Gateway string
}

func extractIPConfig(ipv4Data []*network.IPAMData) ipConfig {
	log.Infof("ensureBridge() ipv4Data %+v", ipv4Data)
	cfg := ipConfig{
		Subnet:  "172.17.0.0/16",
		Gateway: "172.17.0.1",
	}

	if len(ipv4Data) == 0 {
		return cfg
	}

	cfg.Subnet = ipv4Data[0].Pool
	cfg.Gateway = ipv4Data[0].Gateway

	// Docker sometimes returns the gateway with a prefix length, strip it.
	if idx := strings.Index(cfg.Gateway, "/"); idx != -1 {
		cfg.Gateway = cfg.Gateway[:idx]
	}
	return cfg
}

// ensureBridge creates the named bridge if it doesn't already exist,
// brings it up, assigns the gateway address, and adds the host route.
func ensureBridge(bridgeName string, cfg ipConfig) error {
	log.Infof("ensureBridge() bridgeName  %s cfg %s", bridgeName, cfg)
	bridge, err := getOrCreateBridge(bridgeName)
	if err != nil {
		return err
	}
	if err := assignGatewayAddr(bridge, cfg); err != nil {
		return err
	}
	return ensureHostRoute(bridge, cfg.Subnet)
}

// getOrCreateBridge returns the existing bridge link or creates and brings up a new one.
func getOrCreateBridge(bridgeName string) (netlink.Link, error) {
	log.Infof("assignGatewayAddr() bridgeName  %s ", bridgeName)
	if link, err := netlink.LinkByName(bridgeName); err == nil {
		return link, nil
	}
	br := &netlink.Bridge{
		LinkAttrs: netlink.LinkAttrs{Name: bridgeName},
	}
	if err := netlink.LinkAdd(br); err != nil {
		return nil, fmt.Errorf("failed to create bridge: %v", err)
	}
	if err := netlink.LinkSetUp(br); err != nil {
		return nil, fmt.Errorf("failed to bring bridge up: %v", err)
	}
	return br, nil
}

// assignGatewayAddr attaches the gateway IP (with the subnet mask) to the bridge.
func assignGatewayAddr(bridge netlink.Link, cfg ipConfig) error {
	log.Infof("assignGatewayAddr()  bridgeName  %s subnet %s", bridge.Attrs().Name, cfg)
	_, ipNet, err := net.ParseCIDR(cfg.Subnet)
	if err != nil {
		return fmt.Errorf("invalid subnet %s: %v", cfg.Subnet, err)
	}
	addr := &netlink.Addr{
		IPNet: &net.IPNet{
			IP:   net.ParseIP(cfg.Gateway),
			Mask: ipNet.Mask,
		},
	}
	if err := netlink.AddrAdd(bridge, addr); err != nil &&
		!strings.Contains(err.Error(), "file exists") {
		return fmt.Errorf("failed to add gateway addr: %v", err)
	}
	return nil
}

// ensureHostRoute adds the subnet route to the bridge, tolerating the case
// where the route already exists.
func ensureHostRoute(bridge netlink.Link, subnet string) error {
	log.Infof("ensureHostRoute()  bridgeName  %s subnet %s", bridge.Attrs().Name, subnet)
	_, ipNet, err := net.ParseCIDR(subnet)
	if err != nil {
		return fmt.Errorf("invalid subnet %s: %v", subnet, err)
	}
	route := &netlink.Route{
		LinkIndex: bridge.Attrs().Index,
		Dst:       ipNet,
	}
	if err := netlink.RouteAdd(route); err != nil &&
		!strings.Contains(err.Error(), "file exists") {
		return fmt.Errorf("failed to add route: %v", err)
	}
	return nil
}

// detectEgressIface finds the outbound interface used to reach the internet
// by inspecting the route toward 8.8.8.8.
func detectEgressIface() (string, error) {
	out, err := exec.Command(
		"sh", "-c",
		"ip route get 8.8.8.8 | awk '{for(i=1;i<=NF;i++) if ($i==\"dev\") print $(i+1)}'",
	).Output()
	if err != nil {
		return "", fmt.Errorf("failed to detect egress iface: %v", err)
	}

	iface := strings.TrimSpace(string(out))
	if _, err := net.InterfaceByName(iface); err != nil {
		return "", fmt.Errorf("interface %s not found in this namespace", iface)
	}
	log.Infof("detectEgressIface()  detected iface  %s", iface)
	return iface, nil
}

// ensureMasquerade adds a POSTROUTING masquerade rule for the subnet via the
// egress interface if one is not already present.
func ensureMasquerade(subnet, egressIface string) {
	log.Infof("ensureMasquerade()  subnet %s egressIface %s ", subnet, egressIface)
	check := exec.Command(
		"iptables", "-t", "nat", "-C", "POSTROUTING",
		"-s", subnet, "-o", egressIface, "-j", "MASQUERADE",
	)
	if check.Run() != nil {
		// Rule absent — add it
		exec.Command(
			"iptables", "-t", "nat", "-A", "POSTROUTING",
			"-s", subnet, "-o", egressIface, "-j", "MASQUERADE",
		).Run()
	}
}

// enableLocalhostRouting enables the kernel to route packets that originate
// from the host loopback (127.0.0.1) and are DNAT-rewritten to a container IP.
// Without this sysctl, OUTPUT-chain DNAT rules have no effect for loopback traffic.
func enableLocalhostRouting() {
	exec.Command("sysctl", "-w", "net.ipv4.conf.all.route_localnet=1").Run()
}

// ensureForwardRules inserts FORWARD chain rules that allow traffic to flow
// through the bridge in both directions. Without these rules, DNAT-rewritten
// packets are dropped by the kernel before reaching the container.
func ensureForwardRules(bridgeName string) {
	log.Infof("ensureForwardRules() bridgeName %s", bridgeName)
	for _, dir := range []string{"-i", "-o"} {
		check := exec.Command("iptables", "-C", "FORWARD", dir, bridgeName, "-j", "ACCEPT")
		if check.Run() != nil {
			// Rule absent — insert at top so it takes effect before any DROP rules
			exec.Command("iptables", "-I", "FORWARD", "1", dir, bridgeName, "-j", "ACCEPT").Run()
		}
	}
}

// removeMasquerade removes the POSTROUTING masquerade rule added by ensureMasquerade.
func removeMasquerade(subnet, egressIface string) {
	log.Infof("removeMasquerade() subnet %s egressIface %s", subnet, egressIface)
	exec.Command(
		"iptables", "-t", "nat", "-D", "POSTROUTING",
		"-s", subnet, "-o", egressIface, "-j", "MASQUERADE",
	).Run()
}

// removeForwardRules removes the FORWARD chain rules for the bridge on network delete.
func removeForwardRules(bridgeName string) {
	log.Infof("removeForwardRules() bridgeName %s", bridgeName)
	for _, dir := range []string{"-i", "-o"} {
		exec.Command("iptables", "-D", "FORWARD", dir, bridgeName, "-j", "ACCEPT").Run()
	}
}

func applyDNATRule(action string, containerIP string, pm state.PortMapping) error {

	// PREROUTING: rewrites destination for traffic arriving on external interfaces
	//    External client → Host:8080  →  DNAT  →  ContainerIP:80
	//
	// OUTPUT: rewrites destination for traffic originating on the host itself
	//    curl 127.0.0.1:8080  →  DNAT  →  ContainerIP:80

	dest := fmt.Sprintf("%s:%d", containerIP, pm.ContainerPort)

	for _, chain := range []string{"PREROUTING", "OUTPUT"} {
		args := []string{
			"-t", "nat",
			action, chain,
			"-p", pm.Protocol,
			"--dport", pm.HostPort,
			"-j", "DNAT",
			"--to-destination", dest,
		}

		if action == "-A" {
			// Check if rule already exists — prevents duplicate entries on container restart
			checkArgs := []string{"-t", "nat", "-C", chain, "-p", pm.Protocol, "--dport", pm.HostPort, "-j", "DNAT", "--to-destination", dest}
			if exec.Command("iptables", checkArgs...).Run() == nil {
				log.Infof("DNAT rule already exists in %s for %s:%s, skipping", chain, pm.Protocol, pm.HostPort)
				continue
			}
		}

		if err := exec.Command("iptables", args...).Run(); err != nil {
			if chain == "PREROUTING" {
				return fmt.Errorf("failed to %s DNAT rule in %s: %v", action, chain, err)
			}
			log.Warnf("Failed to %s DNAT rule in OUTPUT chain (best-effort): %v", action, err)
		}
	}
	return nil
}

func extractJoinPortMappings(opts map[string]interface{}) []state.PortMapping {
	raw, ok := opts["com.docker.network.portmap"]
	if !ok {
		return nil
	}

	list, ok := raw.([]interface{})
	if !ok {
		return nil
	}

	var result []state.PortMapping

	for _, item := range list {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		hostPortF, ok1 := m["HostPort"].(float64)
		containerPortF, ok2 := m["Port"].(float64)
		protoF, ok3 := m["Proto"].(float64)

		if !ok1 || !ok2 || !ok3 {
			continue
		}

		protocol := "tcp"
		if int(protoF) == 17 {
			protocol = "udp"
		}

		result = append(result, state.PortMapping{
			HostPort:      strconv.Itoa(int(hostPortF)),
			ContainerPort: int(containerPortF),
			Protocol:      protocol,
		})
	}

	return result
}

func extractPortMapString(options map[string]interface{}) string {
	raw, ok := options["com.docker.network.portmap"]
	if !ok {
		return ""
	}

	portList, ok := raw.([]interface{})
	if !ok {
		return ""
	}

	var formatted []string

	for _, p := range portList {
		pm, ok := p.(map[string]interface{})
		if !ok {
			continue
		}

		hostPort := fmt.Sprintf("%v", pm["HostPort"])
		containerPort := fmt.Sprintf("%v", pm["Port"])
		protoNum := fmt.Sprintf("%v", pm["Proto"])

		proto := "tcp"
		if protoNum == "17" {
			proto = "udp"
		}

		formatted = append(formatted,
			fmt.Sprintf("%s->%s/%s", hostPort, containerPort, proto))
	}

	return strings.Join(formatted, ",")
}
