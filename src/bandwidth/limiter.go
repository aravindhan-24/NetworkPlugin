package bandwidth

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
)

type Limiter struct {
	tc *TCController
}

func NewLimiter() *Limiter {
	return &Limiter{
		tc: NewTCController(),
	}
}

func (l *Limiter) ApplyToContainer(sandboxKey, uploadRate, downloadRate string) error {
	if uploadRate == "" && downloadRate == "" {
		log.Infof("No bandwidth limits to apply for %s", sandboxKey)
		return errors.New("no bandwidth limits specified")
	}

	const (
		maxRetries = 10
		retryDelay = 500 * time.Millisecond
	)

	var iface string

	for i := 1; i <= maxRetries; i++ {
		out, err := exec.Command(
			"nsenter", "--net="+sandboxKey,
			"sh", "-c",
			`ip route show default 2>/dev/null | awk '{print $5; exit}' || \
			 ip route get 8.8.8.8 2>/dev/null | awk '{for(i=1;i<=NF;i++) if ($i=="dev") {print $(i+1); exit}}'`,
		).CombinedOutput()

		if err == nil {
			iface = strings.TrimSpace(string(out))
			if iface != "" {
				break
			}
		}

		log.Warnf("Iface detection retry %d/%d failed for %s: %v (%s)", i, maxRetries, sandboxKey, err, strings.TrimSpace(string(out)))
		time.Sleep(retryDelay)
	}

	if iface == "" {
		return fmt.Errorf("failed to detect egress interface in netns %s after retries", sandboxKey)
	}

	log.Infof("Applying bandwidth limits in namespace %s: iface=%s upload=%s download=%s", sandboxKey, iface, uploadRate, downloadRate)

	if err := l.tc.ApplyLimitsInNamespace(sandboxKey, iface, uploadRate, downloadRate); err != nil {
		return fmt.Errorf("tc apply failed in netns %s iface %s: %w", sandboxKey, iface, err)
	}
	log.Infof("Bandwidth limits applied successfully for %s", sandboxKey)
	return nil
}

// RemoveFromContainer removes bandwidth limits from a container
func (l *Limiter) RemoveFromContainer(sandboxKey string) error {
	// Not implemented as tc rules are automatically removed when namespace is destroyed
	return nil
}
