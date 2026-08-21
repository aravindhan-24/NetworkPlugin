package service

import (
	"docker_network_plugin/constants"
	"docker_network_plugin/state"
	"os"
	"path/filepath"

	log "github.com/sirupsen/logrus"
)

func initLogger() {
	log.SetFormatter(&log.TextFormatter{
		FullTimestamp: true,
	})
	log.SetLevel(log.InfoLevel)

}

func checkUser() {
	if os.Geteuid() != 0 {
		log.Fatal("This plugin must be run as root.")
	}
}

func InitStateDir() (*state.Store, error) {
	dir := constants.StateDir

	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}

	return state.NewStore(filepath.Join(dir, "state.json"))
}

func InitService() error {
	initLogger()
	checkUser()
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0644); err != nil {
		return err
	}

	log.Infof("Starting %s plugin...", constants.PluginName)
	return nil
}
