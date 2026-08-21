package state

import (
	"encoding/json"
	"os"
	"sync"

	log "github.com/sirupsen/logrus"
)

type Store struct {
	path  string
	state *State
	mu    sync.RWMutex
}

func NewStore(path string) (*Store, error) {
	store := &Store{
		path:  path,
		state: NewState(),
	}

	if err := store.Load(); err != nil {
		if os.IsNotExist(err) {
			log.Info("No existing state found, starting fresh")
		} else {
			return nil, err
		}
	}

	return store, nil
}

func (s *Store) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(data, s.state); err != nil {
		return err
	}

	log.Infof("Loaded state: %d networks, %d endpoints",
		len(s.state.Networks), len(s.state.Endpoints))
	return nil
}

func (s *Store) Save() error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}

	if err := os.WriteFile(s.path, data, 0644); err != nil {
		return err
	}

	log.Debug("State saved to disk")
	return nil
}

func (s *Store) AddNetwork(network *NetworkConfig) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()

	s.state.Networks[network.ID] = network
	return s.Save()
}

func (s *Store) GetNetwork(id string) (*NetworkConfig, bool) {
	s.state.mu.RLock()
	defer s.state.mu.RUnlock()

	network, ok := s.state.Networks[id]
	return network, ok
}

func (s *Store) DeleteNetwork(id string) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()

	delete(s.state.Networks, id)
	return s.Save()
}

func (s *Store) AddEndpoint(endpoint *EndpointConfig) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()

	s.state.Endpoints[endpoint.ID] = endpoint
	return s.Save()
}

func (s *Store) GetEndpoint(id string) (*EndpointConfig, bool) {
	s.state.mu.RLock()
	defer s.state.mu.RUnlock()

	endpoint, ok := s.state.Endpoints[id]
	return endpoint, ok
}

func (s *Store) UpdateEndpoint(endpoint *EndpointConfig) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()

	s.state.Endpoints[endpoint.ID] = endpoint
	return s.Save()
}

func (s *Store) DeleteEndpoint(id string) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()

	delete(s.state.Endpoints, id)
	return s.Save()
}

func (s *Store) GetAllNetworks() []*NetworkConfig {
	s.state.mu.RLock()
	defer s.state.mu.RUnlock()

	networks := make([]*NetworkConfig, 0, len(s.state.Networks))
	for _, network := range s.state.Networks {
		networks = append(networks, network)
	}
	return networks
}

func (s *Store) GetAllEndpoints() []*EndpointConfig {
	s.state.mu.RLock()
	defer s.state.mu.RUnlock()

	endpoints := make([]*EndpointConfig, 0, len(s.state.Endpoints))
	for _, endpoint := range s.state.Endpoints {
		endpoints = append(endpoints, endpoint)
	}
	return endpoints
}
