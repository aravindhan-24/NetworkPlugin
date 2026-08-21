package main

import (
	"context"
	"docker_network_plugin/constants"
	"docker_network_plugin/plugin"
	"docker_network_plugin/service"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/docker/go-plugins-helpers/network"

	log "github.com/sirupsen/logrus"
)

func main() {
	if err := service.InitService(); err != nil {
		log.Fatal(err)
	}
	store, err := service.InitStateDir()
	if err != nil {
		log.Fatalf("Failed to initialize state store: %v", err)
	}

	driver, err := plugin.NewDriver(store)
	if err != nil {
		log.Fatalf("Failed to create driver: %v", err)
	}

	networkHandler := network.NewHandler(driver)

	// --- Internal socket: network handler listens here (hidden from Docker) ---
	internalSocket := constants.SocketAddress + ".internal"
	os.Remove(internalSocket)
	internalListener, err := net.Listen("unix", internalSocket)
	if err != nil {
		log.Fatalf("Failed to create internal socket: %v", err)
	}
	defer os.Remove(internalSocket)

	// Serve all NetworkDriver.* routes on internal socket
	go func() {
		// sdk.Handler.Serve — serves the library's mux (all NetworkDriver routes)
		if err := networkHandler.Handler.Serve(internalListener); err != nil {
			log.Errorf("Internal handler error: %v", err)
		}
	}()

	// --- Reverse proxy: forwards non-activate requests to internal socket ---
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("unix", internalSocket)
		},
	}
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = "plugin"
		},
		Transport: transport,
	}

	// --- External mux: intercepts /Plugin.Activate, proxies everything else ---
	mux := http.NewServeMux()
	mux.HandleFunc("/Plugin.Activate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"Implements": ["NetworkDriver"]}`)
	})
	mux.Handle("/", proxy)

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		log.Info("Shutting down plugin...")
		driver.Cleanup()
		os.Remove(internalSocket)
		os.Exit(0)
	}()

	// --- External socket: what Docker connects to ---
	if err := os.MkdirAll(filepath.Dir(constants.SocketAddress), 0755); err != nil {
		log.Fatalf("Failed to create socket dir: %v", err)
	}
	os.Remove(constants.SocketAddress)
	externalListener, err := net.Listen("unix", constants.SocketAddress)
	if err != nil {
		log.Fatalf("Failed to listen on socket %s: %v", constants.SocketAddress, err)
	}

	log.Infof("Plugin listening on socket: %s", constants.SocketAddress)
	if err := http.Serve(externalListener, mux); err != nil {
		log.Fatalf("Failed to serve: %v", err)
	}
}
