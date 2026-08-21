package plugin

import (
	"fmt"

	log "github.com/sirupsen/logrus"
	"github.com/vishvananda/netlink"
)

func CreateBridge(name, gateway string) error {
	log.Infof("Creating bridge %s with gateway %s", name, gateway)

	if _, err := netlink.LinkByName(name); err == nil {
		log.Warnf("Bridge %s already exists", name)
		return nil
	}

	bridge := &netlink.Bridge{
		LinkAttrs: netlink.LinkAttrs{
			Name: name,
		},
	}

	if err := netlink.LinkAdd(bridge); err != nil {
		return fmt.Errorf("failed to create bridge: %v", err)
	}

	if err := netlink.LinkSetUp(bridge); err != nil {
		return fmt.Errorf("failed to set bridge up: %v", err)
	}

	addr, err := netlink.ParseAddr(gateway)
	if err != nil {
		return fmt.Errorf("failed to parse gateway address: %v", err)
	}

	if err := netlink.AddrAdd(bridge, addr); err != nil {
		return fmt.Errorf("failed to add address to bridge: %v", err)
	}

	log.Infof("Bridge %s created successfully", name)
	return nil
}

func DeleteBridge(name string) error {
	log.Infof("Deleting bridge %s", name)

	link, err := netlink.LinkByName(name)
	if err != nil {
		log.Warnf("Bridge %s not found: %v", name, err)
		return nil
	}

	if err := netlink.LinkDel(link); err != nil {
		return fmt.Errorf("failed to delete bridge: %v", err)
	}

	log.Infof("Bridge %s deleted successfully", name)
	return nil
}

func CreateVethPair(hostName, guestName string) error {
	log.Infof("Creating veth pair: %s <-> %s", hostName, guestName)

	veth := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{
			Name: hostName,
		},
		PeerName: guestName,
	}

	if err := netlink.LinkAdd(veth); err != nil {
		return fmt.Errorf("failed to create veth pair: %v", err)
	}

	hostLink, err := netlink.LinkByName(hostName)
	if err != nil {
		return err
	}

	if err := netlink.LinkSetUp(hostLink); err != nil {
		return fmt.Errorf("failed to set host veth up: %v", err)
	}

	log.Infof("Veth pair created successfully")
	return nil
}

func AttachToBridge(ifaceName, bridgeName string) error {
	log.Infof("Attaching %s to bridge %s", ifaceName, bridgeName)

	iface, err := netlink.LinkByName(ifaceName)
	if err != nil {
		return fmt.Errorf("failed to find interface: %v", err)
	}

	bridge, err := netlink.LinkByName(bridgeName)
	if err != nil {
		return fmt.Errorf("failed to find bridge: %v", err)
	}

	if err := netlink.LinkSetMaster(iface, bridge); err != nil {
		return fmt.Errorf("failed to attach to bridge: %v", err)
	}

	log.Infof("Interface attached to bridge successfully")
	return nil
}
