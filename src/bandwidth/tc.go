package bandwidth

import (
	"fmt"
	"os/exec"
	"strings"

	log "github.com/sirupsen/logrus"
)

type TCController struct{}

func NewTCController() *TCController {
	return &TCController{}
}

func (tc *TCController) applyEgressLimit(nsPath, iface, uploadRate string) error {
	cmd := exec.Command("nsenter", "--net="+nsPath,
		"tc", "qdisc", "add",
		"dev", iface,
		"root", "tbf",
		"rate", uploadRate,
		"burst", "32kbit",
		"latency", "400ms")

	output, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(output), "File exists") {
		return fmt.Errorf("failed to apply egress limit: %v, output: %s", err, output)
	}
	return nil
}

func (tc *TCController) applyIngressLimit(nsPath, iface, downloadRate string) error {
	cmd := exec.Command(
		"nsenter", "--net="+nsPath,
		"tc", "qdisc", "add",
		"dev", iface,
		"handle", "ffff:",
		"ingress",
	)

	if out, err := cmd.CombinedOutput(); err != nil &&
		!strings.Contains(string(out), "File exists") {
		return fmt.Errorf("failed to add ingress qdisc: %v, output: %s", err, out)
	}

	cmd = exec.Command(
		"nsenter", "--net="+nsPath,
		"tc", "filter", "replace",
		"dev", iface,
		"parent", "ffff:",
		"protocol", "ip",
		"u32",
		"match", "ip", "dst", "0.0.0.0/0",
		"police",
		"rate", downloadRate,
		"burst", "10k",
		"drop",
	)

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to apply ingress limit: %v, output: %s", err, out)
	}
	return nil
}

func (tc *TCController) ApplyLimitsInNamespace(nsPath, iface, uploadRate, downloadRate string) error {
	log.Infof("Applying limits in namespace %s: upload=%s, download=%s",
		nsPath, uploadRate, downloadRate)

	if err := tc.applyEgressLimit(nsPath, iface, uploadRate); err != nil {
		return err
	}

	if err := tc.applyIngressLimit(nsPath, iface, downloadRate); err != nil {
		return err
	}

	log.Infof("Bandwidth limits applied successfully in namespace")
	return nil
}
