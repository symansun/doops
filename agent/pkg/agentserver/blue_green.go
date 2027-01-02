package agentserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/dispatcher"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The Agent installs only the fixed runtime shipped with the image. There is
// no caller-supplied chart, values file, command or route in this operation.
const BlueGreenChart = "/app/skills/image-build/templates/runtime/chart"

type BlueGreenInstall struct {
	Operation      string `json:"operation"`
	SessionID      string `json:"session_id"`
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	Image          string `json:"image"`
	RequestID      string `json:"request_id"`
	ActiveRelease  string `json:"active_release"`
	ActiveWorkload string `json:"active_workload"`
	ActiveImage    string `json:"active_image"`
	ActiveSpec     string `json:"active_spec"`
}

func BlueGreenName(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("bg-%x", sum[:10])
}

func (p BlueGreenInstall) valid() bool {
	tagged := func(image string) bool {
		return len(image) <= 320 && AppImage.MatchString(image) && !strings.Contains(image, "@") &&
			strings.Contains(image, "/") && !strings.HasSuffix(image, ":latest")
	}
	return p.Operation == "blue-green-install" && p.Kind == "deployment" && SafeMachineID(p.RequestID) &&
		p.Name == BlueGreenName(p.RequestID) && p.SessionID == p.Name && InventoryNamespacePattern.MatchString(p.Namespace) &&
		p.ActiveRelease == p.ActiveWorkload && p.ActiveRelease != p.Name && AppLabel.MatchString(p.ActiveRelease) && len(p.ActiveRelease) <= 53 &&
		tagged(p.ActiveImage) && tagged(p.Image) && p.Image != p.ActiveImage &&
		p.ActiveImage[:strings.LastIndexByte(p.ActiveImage, ':')] == p.Image[:strings.LastIndexByte(p.Image, ':')]
}

// Project only template facts locally. Never return a Pod spec, an environment value, or Helm stdout.
const blueGreenProjection = `go-template={{index .metadata.annotations "meta.helm.sh/release-name"}}|{{index .metadata.annotations "meta.helm.sh/release-namespace"}}|{{.spec.replicas}}|{{.status.readyReplicas}}|{{.status.updatedReplicas}}|{{.metadata.generation}}|{{.status.observedGeneration}}|{{index .spec.template.metadata.labels "app.kubernetes.io/name"}}|{{index .spec.template.metadata.labels "app.kubernetes.io/instance"}}|{{with .spec.template.spec}}{{if or .initContainers .volumes .imagePullSecrets .nodeSelector .affinity .overhead .resources .automountServiceAccountToken}}custom{{end}}{{range .containers}}{{if or .env .envFrom .args .command .volumeMounts}}custom{{end}}{{.name}}|{{.image}}|{{range .ports}}{{.name}}:{{.containerPort}}:{{.protocol}};{{end}}|{{.readinessProbe.httpGet.port}}|{{.readinessProbe.httpGet.path}}|{{.resources.requests.cpu}}|{{.resources.requests.memory}}|{{.resources.limits.cpu}}|{{.resources.limits.memory}}{{end}}{{end}}`

var blueGreenQuantity = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(m|Ki|Mi|Gi|Ti|k|M|G|T)?$`)

func (p BlueGreenInstall) Command(ctx context.Context) (HelmCommand, error) {
	var c HelmCommand
	get := func(kind, output string) ([]byte, error) {
		cmd, err := dispatcher.CommandContext(ctx, "kubectl", "get", kind, "--namespace", p.Namespace, "-o", output)
		if err != nil {
			return nil, err
		}
		return cmd.Output()
	}
	raw, err := get("deployment/"+p.ActiveWorkload, blueGreenProjection)
	if err != nil {
		return c, errors.New("cannot verify the active Deployment")
	}
	f := strings.Split(string(raw), "|")
	if len(f) != 18 || f[0] != p.ActiveRelease || f[1] != p.Namespace ||
		!AppRevision.MatchString(f[2]) || f[2] != f[3] || f[2] != f[4] || f[5] != f[6] ||
		f[7] != "doops-http" || f[8] != p.ActiveRelease || f[9] != "app" || f[10] != p.ActiveImage ||
		f[11] != "http:8080:TCP;" || f[12] != "http" || !strings.HasPrefix(f[13], "/") || !AppPath.MatchString(f[13]) ||
		f[2]+"|"+strings.Join(f[14:], "|")+";" != p.ActiveSpec {
		return c, errors.New("active deployment must match the reviewed doops-http release, version, readiness and resource budget")
	}
	for _, quantity := range f[14:] {
		if !blueGreenQuantity.MatchString(quantity) || strings.Trim(quantity, "0.mkKiMGT") == "" {
			return c, errors.New("invalid active resource quantity")
		}
	}

	// An existing broad selector could put the candidate into live traffic
	// as soon as a Pod becomes Ready, before DoApp has approved any cutover.
	raw, err = get("services", "json")
	var services struct {
		Items []struct {
			Metadata struct{ Name string }
			Spec     struct{ Selector map[string]string }
		}
	}
	if err != nil || json.Unmarshal(raw, &services) != nil || services.Items == nil {
		return c, errors.New("cannot verify service selectors")
	}
	active := false
	labels := map[string]string{"app.kubernetes.io/name": "doops-http", "app.kubernetes.io/instance": p.Name}
	for _, service := range services.Items {
		selector := service.Spec.Selector
		matches := len(selector) > 0
		for k, v := range selector {
			if value, exists := labels[k]; !exists || value != v {
				matches = false
			}
		}
		if service.Metadata.Name == p.Name || matches {
			return c, errors.New("candidate conflicts with an existing Service or traffic selector")
		}
		if service.Metadata.Name == p.ActiveRelease && len(selector) == 2 &&
			selector["app.kubernetes.io/instance"] == p.ActiveRelease && selector["app.kubernetes.io/name"] == "doops-http" {
			active = true
		}
	}
	if !active {
		return c, errors.New("active doops-http Service selector not verified")
	}
	id := "doops:" + p.SessionID + ":" + strconv.FormatInt(time.Now().UnixNano(), 10)
	c = HelmCommand{Release: p.Name, Namespace: p.Namespace, MutationID: id, Revision: 1,
		Args: []string{"install", p.Name, BlueGreenChart, "--namespace", p.Namespace, "--atomic", "--wait", "--timeout", "2m",
			"--description", id, "--output=json", "--set-string", "image=" + p.Image, "--set-string", "readinessPath=" + f[13], "--set", "replicas=" + f[2]}}
	for i, key := range []string{"requests.cpu", "requests.memory", "limits.cpu", "limits.memory"} {
		c.Args = append(c.Args, "--set-string", "resources."+key+"="+f[14+i])
	}
	return c, nil
}

func installBlueGreen(ctx context.Context, raw json.RawMessage) (string, error) {
	var p BlueGreenInstall
	if !DoAppDecode(bytes.NewReader(raw), &p) || !p.valid() {
		return "", errors.New("invalid blue-green installation request")
	}
	c, err := p.Command(ctx)
	if err != nil {
		return "", err
	}
	// Install-only: never upgrade, replace, or settle a pre-existing release.
	output, _, err := mutateHelmRelease(ctx, c)
	if err != nil {
		return "", err
	}
	revision, err := ParseHelmReleaseOutput(output, c.MutationID)
	if err != nil || revision != c.Revision {
		return "", helmStepUnknown("helm_mutation_invalid_result", "candidate revision not confirmed")
	}
	if _, err := VerifyHelmReleaseState(ctx, c); err != nil {
		return "", err
	}
	return "Kubernetes operation complete.", nil
}
