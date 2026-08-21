BINARY_NAME=networkplugin
INSTALL_PATH=/usr/local/bin
SERVICE_NAME=NetworkPlugin
SERVICE_FILE=../product_package/bin/$(SERVICE_NAME).service

.PHONY: all build install clean test

all: build

build:
	go build -buildvcs=false -o $(BINARY_NAME) .

install: build
	sudo cp $(BINARY_NAME) $(INSTALL_PATH)/
	sudo chmod +x $(INSTALL_PATH)/$(BINARY_NAME)
	sudo cp $(SERVICE_FILE) /etc/systemd/system/
	sudo systemctl daemon-reload
	sudo systemctl enable $(SERVICE_NAME).service
	sudo systemctl restart $(SERVICE_NAME).service

clean:
	rm -f $(BINARY_NAME)
	sudo systemctl stop $(SERVICE_NAME).service 2>/dev/null || true
	sudo systemctl disable $(SERVICE_NAME).service 2>/dev/null || true
	sudo rm -f /etc/systemd/system/$(SERVICE_NAME).service
	sudo rm -f $(INSTALL_PATH)/$(BINARY_NAME)
	sudo rm -rf /var/lib/docker/$(BINARY_NAME)

test:
	go test -v ./...

deps:
	go mod download
	go mod tidy

run:
	sudo ./$(BINARY_NAME)

logs:
	sudo journalctl -u $(SERVICE_NAME) -f

# Set your dlv path here. You can find it by running `which dlv` in your terminal.
#DLV := "/home/aravindh-14205/go/bin/dlv"

debug-build:
	go build -buildvcs=false -gcflags="all=-N -l" -o $(BINARY_NAME) .

debug-run: debug-build
	sudo systemctl stop $(SERVICE_NAME).service 2>/dev/null || true
	sudo $(DLV) exec ./$(BINARY_NAME) --headless --listen=127.0.0.1:2345 --api-version=2 --accept-multiclient --only-same-user=false
