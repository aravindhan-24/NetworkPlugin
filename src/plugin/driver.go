package plugin

import (
	"docker_network_plugin/bandwidth"
	"docker_network_plugin/state"
	"encoding/json"
	"fmt"
	"net"
	"strconv"

	"github.com/docker/go-plugins-helpers/network"
	"github.com/docker/libnetwork/netlabel"
	lntypes "github.com/docker/libnetwork/types"
	log "github.com/sirupsen/logrus"
	"github.com/vishvananda/netlink"
)

type Driver struct {
	store   *state.Store
	limiter *bandwidth.Limiter
}

func NewDriver(store *state.Store) (*Driver, error) {
	driver := &Driver{
		store:   store,
		limiter: bandwidth.NewLimiter(),
	}

	if err := driver.restore(); err != nil {
		log.Warnf("Failed to restore state: %v", err)
	}

	return driver, nil
}

func (d *Driver) reconcileEndpoints() error {
	endpoints := d.store.GetAllEndpoints()
	log.Infof("Reconciling %d endpoints", len(endpoints))

	for _, ep := range endpoints {
		log.Infof("Reconciling endpoint %s", ep.ID[:12])

		network, _ := d.store.GetNetwork(ep.NetworkID)
		if network == nil {
			log.Warnf("Network %s not found for endpoint %s",
				ep.NetworkID[:12], ep.ID[:12])
			continue
		}

		_, hostExists := linkExists(ep.VethHost)
		_, guestExists := linkExists(ep.VethGuest)

		// If hostExists guest will exits as well because they are created in pairs, if one does not exist the other one will also not exist
		if hostExists && guestExists {
			// CASE: ONLY_PLUGIN_RESTARTS:
			// Both veths exist, check if they are still attached to the bridge. If yes, we can assume endpoint is fully
			attached, err := isAttachedToBridge(ep.VethHost, network.BridgeName)
			if err == nil && attached {
				log.Infof("Endpoint %s already reconciled", ep.ID[:12])
				continue
			}
		} else {
			log.Warnf("Endpoint %s has no veths, removing from state", ep.ID[:12])
			// Delete endpoint from state if not found on host to avoid orphaned state
			if err := d.store.DeleteEndpoint(ep.ID); err != nil {
				log.Errorf("Failed to delete orphaned endpoint %s: %v", ep.ID[:12], err)
			}
			continue
		}
		log.Warnf("Endpoint %s out of sync, recreating", ep.ID[:12])
		// Create endpoint from state.json file
		if err := d.createEndpointFromState(ep, network); err != nil {
			log.Errorf("Failed to recreate endpoint %s: %v", ep.ID[:12], err)
			continue
		}
		log.Infof("Endpoint %s reconciled successfully", ep.ID[:12])
	}
	return nil
}

func (d *Driver) createEndpointFromState(ep *state.EndpointConfig, network *state.NetworkConfig) error {
	log.Infof("Creating endpoint %s from state", ep.ID[:12])
	bridge, err := netlink.LinkByName(network.BridgeName)
	if err != nil {
		return fmt.Errorf("bridge %s not found", network.BridgeName)
	}

	// If the veth pair already exists (plugin restart) skip LinkAdd —
	// just re-attach. LinkAdd on an existing interface returns EEXIST.
	host, hostErr := netlink.LinkByName(ep.VethHost)
	if hostErr != nil {
		// Veths are missing; create them fresh.
		veth := &netlink.Veth{
			LinkAttrs: netlink.LinkAttrs{Name: ep.VethHost},
			PeerName:  ep.VethGuest,
		}
		if err := netlink.LinkAdd(veth); err != nil {
			return fmt.Errorf("veth create failed: %v", err)
		}
		host, hostErr = netlink.LinkByName(ep.VethHost)
		if hostErr != nil {
			return fmt.Errorf("host veth %s not found after create: %v", ep.VethHost, hostErr)
		}
	}

	if err := netlink.LinkSetMaster(host, bridge); err != nil {
		return fmt.Errorf("attach to bridge failed: %v", err)
	}

	if err := netlink.LinkSetUp(host); err != nil {
		return fmt.Errorf("host veth up failed: %v", err)
	}

	return nil
}

func (d *Driver) restore() error {
	networks := d.store.GetAllNetworks()
	log.Infof("Restoring %d networks from state", len(networks))

	for _, network := range networks {
		log.Infof("Restoring network %s", network.ID[:12])

		var bridge netlink.Link
		var err error

		// check bridge exists if not create bridge
		bridge, exists := linkExists(network.BridgeName)
		if !exists {
			log.Warnf("Bridge %s missing, recreating", network.BridgeName)
			br := &netlink.Bridge{
				LinkAttrs: netlink.LinkAttrs{
					Name: network.BridgeName,
				},
			}
			if err := netlink.LinkAdd(br); err != nil {
				return fmt.Errorf("failed to create bridge %s: %v", network.BridgeName, err)
			}
			bridge = br
		} else {
			log.Infof("Bridge %s already exists", bridge.Attrs().Name)
		}

		// Ensure bridge is UP(LinkSetUp enables the link device. Equivalent to: `ip link set $link up`)
		if err := netlink.LinkSetUp(bridge); err != nil {
			return fmt.Errorf("failed to bring bridge %s up: %v", network.BridgeName, err)
		}

		// Ensure gateway IP exists
		// Derive prefix length from the stored subnet (e.g. "10.10.0.0/24" → /24)
		_, ipNet, parseErr := net.ParseCIDR(network.Subnet)
		if parseErr != nil {
			return fmt.Errorf("failed to parse subnet %s: %v", network.Subnet, parseErr)
		}
		prefixLen, _ := ipNet.Mask.Size()
		addr, err := netlink.ParseAddr(fmt.Sprintf("%s/%d", network.Gateway, prefixLen))
		if err != nil {
			return fmt.Errorf("failed to parse gateway for %s: %v", network.BridgeName, err)
		}

		addrs, err := netlink.AddrList(bridge, netlink.FAMILY_V4)
		if err != nil {
			return fmt.Errorf("failed to list addresses on %s: %v", network.BridgeName, err)
		}

		ipExists := false
		for _, a := range addrs {
			if a.IP.Equal(addr.IP) {
				ipExists = true
				break
			}
		}

		if !ipExists {
			if err := netlink.AddrAdd(bridge, addr); err != nil {
				return fmt.Errorf("failed to add addr to bridge %s: %v", network.BridgeName, err)
			}
			log.Infof("Added gateway %s to bridge %s", addr.IP, network.BridgeName)
		}

		// iptables rules don't survive reboots — restore them for each network
		ensureForwardRules(network.BridgeName)

		egressIface, err := detectEgressIface()
		if err != nil {
			log.Warnf("Could not detect egress iface during restore: %v", err)
		} else {
			ensureMasquerade(network.Subnet, egressIface)
		}
	}

	if err := d.reconcileEndpoints(); err != nil {
		return fmt.Errorf("endpoint reconciliation failed: %v", err)
	}

	log.Infof("Restore completed successfully")
	return nil
}

func (d *Driver) GetCapabilities() (*network.CapabilitiesResponse, error) {
	log.Debug("GetCapabilities called")
	return &network.CapabilitiesResponse{
		// Scope: local — this driver manages resources only on this host.
		// Bridges, veth pairs, and iptables rules are all node-specific.
		// Use "global" only for cluster-aware drivers (e.g. overlay/Swarm).
		Scope: network.LocalScope,

		// ConnectivityScope: omitted — libnetwork will copy Scope ("local").
		// Containers on this network can only reach each other on the same host.
		// Set to "global" if you want cross-node reachability with local allocation.
		ConnectivityScope: "",
	}, nil
}

func (d *Driver) CreateNetwork(req *network.CreateNetworkRequest) error {
	log.Infof("CreateNetwork: %s", req.NetworkID[:12])

	limits := extractNetworkBandwidthOptions(req.Options)
	ipCfg := extractIPConfig(req.IPv4Data)
	bridgeName := fmt.Sprintf("ctr-bridge-%s", req.NetworkID[:4]) // ctr-bridge-XXXX = 15 chars (max 15)

	log.Infof("Creating network upload=%s download=%s subnet=%s gateway=%s",
		limits.Upload, limits.Download, ipCfg.Subnet, ipCfg.Gateway)

	if err := ensureBridge(bridgeName, ipCfg); err != nil {
		return err
	}

	egressIface, err := detectEgressIface()
	if err != nil {
		return err
	}

	ensureMasquerade(ipCfg.Subnet, egressIface)
	ensureForwardRules(bridgeName)
	enableLocalhostRouting() // required for OUTPUT-chain DNAT to reach containers from 127.0.0.1

	networkConfig := &state.NetworkConfig{
		ID:         req.NetworkID,
		BridgeName: bridgeName,
		Gateway:    ipCfg.Gateway,
		Subnet:     ipCfg.Subnet,
		Options:    req.Options,
	}

	if err := d.store.AddNetwork(networkConfig); err != nil {
		return fmt.Errorf("failed to save network config: %v", err)
	}

	log.Infof("Network %s created successfully", req.NetworkID[:12])
	return nil
}

func (d *Driver) DeleteNetwork(req *network.DeleteNetworkRequest) error {
	log.Infof("DeleteNetwork: %s", req.NetworkID[:12])

	networkConfig, ok := d.store.GetNetwork(req.NetworkID)
	if !ok {
		log.Warnf("Network %s not found in state", req.NetworkID[:12])
		return nil
	}

	// Delete bridge
	if err := DeleteBridge(networkConfig.BridgeName); err != nil {
		log.Errorf("Failed to delete bridge: %v", err)
	}
	removeForwardRules(networkConfig.BridgeName)

	// Remove the POSTROUTING masquerade rule added at CreateNetwork time
	egressIface, err := detectEgressIface()
	if err != nil {
		log.Warnf("Could not detect egress iface during DeleteNetwork: %v", err)
	} else {
		removeMasquerade(networkConfig.Subnet, egressIface)
	}

	// Remove from state
	if err := d.store.DeleteNetwork(req.NetworkID); err != nil {
		return err
	}

	log.Infof("Network %s deleted successfully", req.NetworkID[:12])
	return nil
}

func (d *Driver) CreateEndpoint(req *network.CreateEndpointRequest) (*network.CreateEndpointResponse, error) {
	log.Infof("CreateEndpoint: %s on network %s", req.EndpointID[:12], req.NetworkID[:12])
	networkConfig, ok := d.store.GetNetwork(req.NetworkID)
	if !ok {
		return nil, fmt.Errorf("network %s not found", req.NetworkID)
	}

	vethHost, vethGuest, err := createAndAttachVeth(req.EndpointID, networkConfig.BridgeName)
	if err != nil {
		return nil, err
	}

	endpointConfig := buildEndpointConfig(req, networkConfig, vethHost, vethGuest)

	if err := d.store.AddEndpoint(endpointConfig); err != nil {
		return nil, err
	}

	log.Infof("Endpoint %s created successfully", req.EndpointID[:12])
	return &network.CreateEndpointResponse{
		Interface: &network.EndpointInterface{},
	}, nil
}
func (d *Driver) Join(req *network.JoinRequest) (*network.JoinResponse, error) {
	log.Infof("Join: endpoint %s, sandbox %s", req.EndpointID[:12], req.SandboxKey)

	endpoint, _, err := d.loadEndpointWithIP(req.EndpointID)
	if err != nil {
		return nil, err
	}

	mappings := extractJoinPortMappings(req.Options)
	if len(mappings) > 0 {
		log.Infof("Join captured port mappings: %+v", mappings)
		endpoint.PortMappings = mappings
		if rawPM, ok := req.Options["com.docker.network.portmap"]; ok {
			endpoint.Options["com.docker.network.portmap"] = rawPM
		}
		if err := d.store.UpdateEndpoint(endpoint); err != nil {
			return nil, err
		}
	}

	endpointConfig, networkConfig, err := d.resolveJoinConfigs(req.EndpointID)
	if err != nil {
		return nil, err
	}

	if err := d.attachSandbox(endpointConfig, req.SandboxKey); err != nil {
		return nil, err
	}

	d.applyBandwidthWithRetryAsync(req.EndpointID, req.SandboxKey, endpointConfig, networkConfig)

	return buildJoinResponse(req.EndpointID, endpointConfig, networkConfig), nil
}

func (d *Driver) DeleteEndpoint(req *network.DeleteEndpointRequest) error {
	log.Infof("DeleteEndpoint: %s", req.EndpointID[:12])

	endpointConfig, ok := d.store.GetEndpoint(req.EndpointID)
	if !ok {
		log.Warnf("Endpoint %s not found in state", req.EndpointID[:12])
		return nil
	}

	if endpointConfig.VethHost != "" {
		link, err := netlink.LinkByName(endpointConfig.VethHost)
		if err == nil {
			if err := netlink.LinkDel(link); err != nil {
				log.Warnf(
					"Failed to delete veth %s: %v",
					endpointConfig.VethHost, err,
				)
			}
		}
	}
	if err := d.store.DeleteEndpoint(req.EndpointID); err != nil {
		log.Errorf("Failed to delete endpoint from state: %v", err)
	}

	log.Infof("Endpoint %s deleted successfully", req.EndpointID[:12])
	return nil
}

func (d *Driver) Leave(req *network.LeaveRequest) error {
	log.Infof("Leave: endpoint %s", req.EndpointID[:12])

	endpointConfig, ok := d.store.GetEndpoint(req.EndpointID)
	if !ok {
		log.Warnf("Endpoint %s not found in state during Leave", req.EndpointID[:12])
		return nil
	}

	if endpointConfig.SandboxKey != "" {
		if err := d.limiter.RemoveFromContainer(endpointConfig.SandboxKey); err != nil {
			log.Warnf(
				"Failed to cleanup bandwidth for endpoint %s: %v",
				req.EndpointID[:12], err,
			)
		}
	}
	log.Infof("Leave completed for endpoint %s", req.EndpointID[:12])
	return nil
}

func (d *Driver) loadEndpointWithIP(id string) (*state.EndpointConfig, string, error) {
	endpoint, ok := d.store.GetEndpoint(id)
	if !ok {
		return nil, "", fmt.Errorf("endpoint %s not found", id)
	}
	if endpoint.IPAddress == "" {
		return nil, "", fmt.Errorf("no IP assigned to endpoint %s", id)
	}
	ip, _, err := net.ParseCIDR(endpoint.IPAddress)
	if err != nil {
		return nil, "", fmt.Errorf("invalid endpoint IP: %v", err)
	}
	return endpoint, ip.String(), nil
}

func (d *Driver) ProgramExternalConnectivity(req *network.ProgramExternalConnectivityRequest) error {
	log.Infof("ProgramExternalConnectivity: endpoint %s", req.EndpointID[:12])

	endpoint, containerIP, err := d.loadEndpointWithIP(req.EndpointID)
	if err != nil {
		return err
	}
	portMappings := extractPortMappings(endpoint.Options)
	if len(portMappings) == 0 {
		portMappings = endpoint.PortMappings
	}

	if len(portMappings) == 0 {
		log.Infof("No port mappings for endpoint %s", req.EndpointID[:12])
		return nil
	}

	for _, pm := range portMappings {
		if err := applyDNATRule("-A", containerIP, pm); err != nil {
			return err
		}
		log.Infof("Mapped host:%s -> %s:%d/%s",
			pm.HostPort, containerIP, pm.ContainerPort, pm.Protocol)
	}
	return nil
}

func (d *Driver) RevokeExternalConnectivity(req *network.RevokeExternalConnectivityRequest) error {
	log.Infof("RevokeExternalConnectivity: endpoint %s", req.EndpointID[:12])

	endpoint, containerIP, err := d.loadEndpointWithIP(req.EndpointID)
	if err != nil {
		return err
	}
	portMappings := extractPortMappings(endpoint.Options)
	if len(portMappings) == 0 {
		portMappings = endpoint.PortMappings
	}
	for _, pm := range portMappings {
		if err := applyDNATRule("-D", containerIP, pm); err != nil {
			log.Warnf("Failed removing mapping host:%s -> %s:%d/%s : %v",
				pm.HostPort, containerIP, pm.ContainerPort, pm.Protocol, err)
		} else {
			log.Infof("Removed mapping host:%s -> %s:%d/%s",
				pm.HostPort, containerIP, pm.ContainerPort, pm.Protocol)
		}
	}
	return nil
}

func (d *Driver) EndpointInfo(req *network.InfoRequest) (*network.InfoResponse, error) {
	log.Debugf("EndpointInfo called for %s", req.EndpointID[:12])

	log.Infof("All endpoints in memory: %+v", d.store.GetAllEndpoints())

	endpoint, ok := d.store.GetEndpoint(req.EndpointID)
	if !ok {
		return nil, fmt.Errorf("endpoint %s not found", req.EndpointID)
	}

	info := make(map[string]string)

	if rawExp, ok := endpoint.Options["com.docker.network.endpoint.exposedports"]; ok {
		if arr, ok := rawExp.([]interface{}); ok {
			exposed := []lntypes.TransportPort{}
			for _, item := range arr {
				if m, ok := item.(map[string]interface{}); ok {
					port, _ := m["Port"].(float64)
					proto, _ := m["Proto"].(float64)
					exposed = append(exposed, lntypes.TransportPort{
						Port:  uint16(port),
						Proto: lntypes.Protocol(int(proto)),
					})
				}
			}
			if len(exposed) > 0 {
				if b, err := json.Marshal(exposed); err == nil {
					info[netlabel.ExposedPorts] = string(b)
				}
			}
		}
	}

	var bindings []lntypes.PortBinding

	if rawPM, ok := endpoint.Options[netlabel.PortMap]; ok {
		switch v := rawPM.(type) {
		case []interface{}:
			for _, item := range v {
				if m, ok := item.(map[string]interface{}); ok {
					hostPort, _ := m["HostPort"].(float64)
					containerPort, _ := m["Port"].(float64)
					proto, _ := m["Proto"].(float64)
					if hostPort == 0 {
						continue
					}
					b := lntypes.PortBinding{
						Port:     uint16(containerPort),
						Proto:    lntypes.Protocol(int(proto)),
						HostPort: uint16(hostPort),
						HostIP:   net.ParseIP("0.0.0.0"),
					}
					bindings = append(bindings, b)
				}
			}
		case []lntypes.PortBinding:
			bindings = v
		}
	}

	if len(bindings) == 0 {
		for _, pm := range endpoint.PortMappings {
			hostPort, err := strconv.Atoi(pm.HostPort)
			if err != nil {
				continue
			}
			proto := lntypes.Protocol(lntypes.TCP)
			if pm.Protocol == "udp" {
				proto = lntypes.Protocol(lntypes.UDP)
			}
			bindings = append(bindings, lntypes.PortBinding{
				Port:     uint16(pm.ContainerPort),
				Proto:    proto,
				HostPort: uint16(hostPort),
				HostIP:   net.ParseIP("0.0.0.0"),
			})
		}
	}

	if len(bindings) > 0 {
		if b, err := json.Marshal(bindings); err == nil {
			info[netlabel.PortMap] = string(b)
		}
	}

	return &network.InfoResponse{Value: info}, nil
}

// Swarm-scoped
// AllocateNetwork is called for swarm-scoped networks
func (d *Driver) AllocateNetwork(req *network.AllocateNetworkRequest) (*network.AllocateNetworkResponse, error) {
	log.Debug("AllocateNetwork called")
	return &network.AllocateNetworkResponse{}, nil
}

// Cleanup performs cleanup operations
func (d *Driver) Cleanup() error {
	log.Info("Performing cleanup")
	return nil
}

func (d *Driver) FreeNetwork(req *network.FreeNetworkRequest) error {
	log.Debug("FreeNetwork called")
	return nil
}

// DiscoverNew is called when a new discovery event occurs
func (d *Driver) DiscoverNew(req *network.DiscoveryNotification) error {
	log.Debug("DiscoverNew called")
	return nil
}

// DiscoverDelete is called when a discovery deletion occurs
func (d *Driver) DiscoverDelete(req *network.DiscoveryNotification) error {
	log.Debug("DiscoverDelete called")
	return nil
}
