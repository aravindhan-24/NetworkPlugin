package state

import "sync"

type NetworkConfig struct {
	ID         string                 `json:"id"`
	BridgeName string                 `json:"bridge_name"`
	Gateway    string                 `json:"gateway"`
	Subnet     string                 `json:"subnet"`
	Options    map[string]interface{} `json:"options"`
}

type EndpointConfig struct {
	ID           string                 `json:"id"`
	NetworkID    string                 `json:"network_id"`
	VethHost     string                 `json:"veth_host"`
	VethGuest    string                 `json:"veth_guest"`
	MacAddress   string                 `json:"mac_address"`
	IPAddress    string                 `json:"ip_address"`
	SandboxKey   string                 `json:"sandbox_key"`
	PortMappings []PortMapping          `json:"port_mappings"`
	Options      map[string]interface{} `json:"options"`
}

type PortMapping struct {
	HostPort      string `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"`
}

type State struct {
	Networks  map[string]*NetworkConfig  `json:"networks"`
	Endpoints map[string]*EndpointConfig `json:"endpoints"`
	mu        sync.RWMutex
}

func NewState() *State {
	return &State{
		Networks:  make(map[string]*NetworkConfig),
		Endpoints: make(map[string]*EndpointConfig),
	}
}
