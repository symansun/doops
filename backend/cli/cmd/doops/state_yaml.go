package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	stateAPIVersion        = "doops.sh/v1alpha1"
	kindCredential         = "Credential"
	kindMachine            = "Machine"
	kindBusinessSystem     = "BusinessSystem"
	kindCatalogAsset       = "CatalogAsset"
	kindMonitorSchedule    = "MonitorSchedule"
	maxStateYAMLFileBytes  = 4 << 20 // 4 MiB per file (large asset inventories)
	exportFetchConcurrency = 8
)

const stateExportUsage = `Usage:
  doops export --target <t> [--kind all|credential,machine,system,catalog,schedule] [--tag <tag> ...] [--out-dir <dir> | --out <file>]

Export live DoOps control-plane state (credentials metadata, machines, business systems,
resource catalog, and monitor schedules) as declarative YAML for Git/CNB version control.
Credential exports contain metadata and target grants ONLY — never secret payloads.
`

const stateDiffUsage = `Usage:
  doops diff --target <t> -f <file|dir|-> [-f ...]

Preview drift between local declarative YAML manifests and live Gateway state (zero writes).
`

const stateApplyUsage = `Usage:
  doops apply --target <t> -f <file|dir|-> [-f ...] [--dry-run]

Idempotently sync declarative YAML manifests (Credential, Machine, BusinessSystem,
CatalogAsset, MonitorSchedule) to Gateway in topological dependency order.
Credential manifests never carry secret payloads; credentials without an active version
report needs_payload with the stdin-only configure command.
`

var (
	credKeyNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	validCredScopes    = map[string]bool{"platform": true, "personal": true}
	validCredTypes     = map[string]bool{
		"opaque":         true,
		"gitToken":       true,
		"registry":       true,
		"tls":            true,
		"helmRepository": true,
		"modelProvider":  true,
	}
)

// ── YAML document schemas ───────────────────────────────────────────────────

type credentialYAMLDoc struct {
	APIVersion string                 `yaml:"apiVersion"`
	Kind       string                 `yaml:"kind"`
	Metadata   credentialYAMLMetadata `yaml:"metadata"`
	Spec       credentialYAMLSpec     `yaml:"spec"`
}

type credentialYAMLMetadata struct {
	Name string `yaml:"name"`
}

type credentialYAMLSpec struct {
	Scope  string                `yaml:"scope,omitempty"`
	Type   string                `yaml:"type"`
	Grants []credentialYAMLGrant `yaml:"grants,omitempty"`
}

type credentialYAMLGrant struct {
	Target          cliMonitorTargetRef     `yaml:"target"`
	Namespace       string                  `yaml:"namespace,omitempty"`
	Use             string                  `yaml:"use"`
	RequiredKeys    []string                `yaml:"required_keys,omitempty"`
	Workload        *credentialYAMLWorkload `yaml:"workload,omitempty"`
	DatabaseAssetID string                  `yaml:"database_asset_id,omitempty"`
	EnvironmentID   string                  `yaml:"environment_id,omitempty"`
	DatabaseEngine  string                  `yaml:"database_engine,omitempty"`
	DatabaseName    string                  `yaml:"database_name,omitempty"`
	ImageRepository string                  `yaml:"image_repository,omitempty"`
	ImageDigest     string                  `yaml:"image_digest,omitempty"`
	HelmRelease     string                  `yaml:"helm_release,omitempty"`
	HelmChart       string                  `yaml:"helm_chart,omitempty"`
}

type credentialYAMLWorkload struct {
	Kind string `yaml:"kind,omitempty"`
	Name string `yaml:"name,omitempty"`
}

type machineYAMLDoc struct {
	APIVersion string              `yaml:"apiVersion"`
	Kind       string              `yaml:"kind"`
	Metadata   machineYAMLMetadata `yaml:"metadata"`
	Spec       machineYAMLSpec     `yaml:"spec"`
}

type machineYAMLMetadata struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
}

type machineYAMLSpec struct {
	Kind        string               `yaml:"kind"`
	Address     string               `yaml:"address,omitempty"`
	CPUCount    *int64               `yaml:"cpu_count,omitempty"`
	MemoryGiB   *float64             `yaml:"memory_gib,omitempty"`
	DiskGiB     *float64             `yaml:"disk_gib,omitempty"`
	HostAssetID string               `yaml:"host_asset_id,omitempty"`
	Target      *cliMonitorTargetRef `yaml:"target,omitempty"`
	Tags        []string             `yaml:"tags,omitempty"`
	SSH         *machineYAMLSSH      `yaml:"ssh,omitempty"`
}

type machineYAMLSSH struct {
	Credential string               `yaml:"credential"`
	Target     *cliMonitorTargetRef `yaml:"target,omitempty"`
	Username   string               `yaml:"username,omitempty"`
	Port       int                  `yaml:"port,omitempty"`
}

type businessSystemYAMLDoc struct {
	APIVersion string                     `yaml:"apiVersion"`
	Kind       string                     `yaml:"kind"`
	Metadata   businessSystemYAMLMetadata `yaml:"metadata"`
	Spec       businessSystemYAMLSpec     `yaml:"spec"`
}

type businessSystemYAMLMetadata struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
}

type businessSystemYAMLSpec struct {
	Owner    string                      `yaml:"owner,omitempty"`
	Active   *bool                       `yaml:"active,omitempty"`
	Websites []businessSystemYAMLWebsite `yaml:"websites,omitempty"`
}

type businessSystemYAMLWebsite struct {
	Name        string               `yaml:"name"`
	URL         string               `yaml:"url"`
	Environment string               `yaml:"environment,omitempty"`
	Target      *cliMonitorTargetRef `yaml:"target,omitempty"`
	Tags        []string             `yaml:"tags,omitempty"`
}

type catalogAssetYAMLDoc struct {
	APIVersion string                   `yaml:"apiVersion"`
	Kind       string                   `yaml:"kind"`
	Metadata   catalogAssetYAMLMetadata `yaml:"metadata"`
	Spec       catalogAssetYAMLSpec     `yaml:"spec"`
}

type catalogAssetYAMLMetadata struct {
	ID   string `yaml:"id,omitempty"`
	Name string `yaml:"name"`
}

type catalogAssetYAMLSpec struct {
	Kind        string               `yaml:"kind"`
	Environment string               `yaml:"environment,omitempty"`
	Target      *cliMonitorTargetRef `yaml:"target,omitempty"`
	Details     map[string]string    `yaml:"details"`
}

// ── Normalized internal bundle ──────────────────────────────────────────────

type normalizedCredentialSpec struct {
	Source string
	Name   string
	Scope  string
	Type   string
	Grants []credentialGrantScope
}

type normalizedMachineSpec struct {
	Source      string
	AssetID     string
	Name        string
	Kind        string
	Address     string
	CPUCount    *int64
	MemoryGiB   *float64
	DiskGiB     *float64
	HostAssetID string
	Cluster     string
	Instance    string
	Tags        []string
	SSH         *machineYAMLSSH
}

type normalizedBusinessSystemSpec struct {
	Source   string
	AssetID  string
	Name     string
	Owner    string
	Active   bool
	Websites []cliBusinessWebsite
}

type normalizedCatalogSpec struct {
	Source      string
	ID          string
	Name        string
	Kind        string
	Environment string
	Cluster     string
	Instance    string
	Details     map[string]string
}

type stateManifestBundle struct {
	Credentials []normalizedCredentialSpec
	Machines    []normalizedMachineSpec
	Systems     []normalizedBusinessSystemSpec
	Catalog     []normalizedCatalogSpec
	Schedules   []normalizedScheduleSpec
}

func (b *stateManifestBundle) total() int {
	return len(b.Credentials) + len(b.Machines) + len(b.Systems) + len(b.Catalog) + len(b.Schedules)
}

// ── Strict multi-kind YAML decoding ─────────────────────────────────────────

func loadStateManifestFiles(paths []string) (*stateManifestBundle, error) {
	bundle := &stateManifestBundle{}
	seenCred := map[string]string{}
	seenMachine := map[string]string{}
	seenSystem := map[string]string{}
	seenCatalogID := map[string]string{}
	seenSchedID := map[string]string{}
	seenSchedAnon := map[string]string{}

	processBytes := func(source string, data []byte) error {
		if len(data) > maxStateYAMLFileBytes {
			return fmt.Errorf("%s exceeds %d byte limit", source, maxStateYAMLFileBytes)
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		docIndex := 0
		for {
			var node yaml.Node
			err := dec.Decode(&node)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fmt.Errorf("%s (document #%d): %w", source, docIndex+1, err)
			}
			docIndex++
			if node.Kind == 0 || (node.Kind == yaml.DocumentNode && (len(node.Content) == 0 || node.Content[0].Tag == "!!null")) {
				continue
			}
			var rawBuf bytes.Buffer
			enc := yaml.NewEncoder(&rawBuf)
			if err := enc.Encode(&node); err != nil {
				return fmt.Errorf("%s#%d: %w", source, docIndex, err)
			}
			_ = enc.Close()
			docBytes := rawBuf.Bytes()

			var header struct {
				APIVersion string `yaml:"apiVersion"`
				Kind       string `yaml:"kind"`
			}
			if err := yaml.Unmarshal(docBytes, &header); err != nil {
				return fmt.Errorf("%s#%d: %w", source, docIndex, err)
			}
			docRef := fmt.Sprintf("%s#%d", source, docIndex)
			if strings.TrimSpace(header.APIVersion) != stateAPIVersion {
				return fmt.Errorf("%s: unsupported apiVersion %q (want %q)", docRef, header.APIVersion, stateAPIVersion)
			}

			strictDecode := func(dst any) error {
				sd := yaml.NewDecoder(bytes.NewReader(docBytes))
				sd.KnownFields(true)
				return sd.Decode(dst)
			}

			switch strings.TrimSpace(header.Kind) {
			case kindCredential:
				var doc credentialYAMLDoc
				if err := strictDecode(&doc); err != nil {
					return fmt.Errorf("%s: invalid %s manifest (secret payload fields are forbidden): %w", docRef, kindCredential, err)
				}
				spec, err := normalizeCredentialYAML(docRef, doc)
				if err != nil {
					return err
				}
				if prev, dup := seenCred[spec.Name]; dup {
					return fmt.Errorf("duplicate Credential metadata.name %q in %s and %s", spec.Name, prev, docRef)
				}
				seenCred[spec.Name] = docRef
				bundle.Credentials = append(bundle.Credentials, spec)

			case kindMachine:
				var doc machineYAMLDoc
				if err := strictDecode(&doc); err != nil {
					return fmt.Errorf("%s: %w", docRef, err)
				}
				spec, err := normalizeMachineYAML(docRef, doc)
				if err != nil {
					return err
				}
				if prev, dup := seenMachine[spec.AssetID]; dup {
					return fmt.Errorf("duplicate Machine metadata.id %q in %s and %s", spec.AssetID, prev, docRef)
				}
				seenMachine[spec.AssetID] = docRef
				bundle.Machines = append(bundle.Machines, spec)

			case kindBusinessSystem:
				var doc businessSystemYAMLDoc
				if err := strictDecode(&doc); err != nil {
					return fmt.Errorf("%s: %w", docRef, err)
				}
				spec, err := normalizeBusinessSystemYAML(docRef, doc)
				if err != nil {
					return err
				}
				if prev, dup := seenSystem[spec.AssetID]; dup {
					return fmt.Errorf("duplicate BusinessSystem metadata.id %q in %s and %s", spec.AssetID, prev, docRef)
				}
				seenSystem[spec.AssetID] = docRef
				bundle.Systems = append(bundle.Systems, spec)

			case kindCatalogAsset:
				var doc catalogAssetYAMLDoc
				if err := strictDecode(&doc); err != nil {
					return fmt.Errorf("%s: %w", docRef, err)
				}
				spec, err := normalizeCatalogYAML(docRef, doc)
				if err != nil {
					return err
				}
				if spec.ID != "" {
					if prev, dup := seenCatalogID[spec.ID]; dup {
						return fmt.Errorf("duplicate CatalogAsset metadata.id %q in %s and %s", spec.ID, prev, docRef)
					}
					seenCatalogID[spec.ID] = docRef
				}
				bundle.Catalog = append(bundle.Catalog, spec)

			case kindMonitorSchedule:
				var doc monitorScheduleYAMLDoc
				if err := strictDecode(&doc); err != nil {
					return fmt.Errorf("%s: %w", docRef, err)
				}
				spec, err := normalizeMonitorScheduleYAMLDoc(docRef, doc)
				if err != nil {
					return err
				}
				if spec.ID != "" {
					if prev, dup := seenSchedID[spec.ID]; dup {
						return fmt.Errorf("duplicate MonitorSchedule metadata.id %q in %s and %s", spec.ID, prev, docRef)
					}
					seenSchedID[spec.ID] = docRef
				} else {
					if prev, dup := seenSchedAnon[spec.Name]; dup {
						return fmt.Errorf("duplicate MonitorSchedule metadata.name %q without metadata.id in %s and %s", spec.Name, prev, docRef)
					}
					seenSchedAnon[spec.Name] = docRef
				}
				bundle.Schedules = append(bundle.Schedules, spec)

			default:
				return fmt.Errorf("%s: unsupported kind %q (want Credential, Machine, BusinessSystem, CatalogAsset, or MonitorSchedule)", docRef, header.Kind)
			}
		}
		return nil
	}

	for _, rawPath := range paths {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		if p == "-" {
			data, err := io.ReadAll(io.LimitReader(cliScheduleStdin, maxStateYAMLFileBytes+1))
			if err != nil {
				return nil, fmt.Errorf("read stdin: %w", err)
			}
			if err := processBytes("stdin", data); err != nil {
				return nil, err
			}
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", p, err)
		}
		if info.IsDir() {
			entries, err := os.ReadDir(p)
			if err != nil {
				return nil, fmt.Errorf("read dir %s: %w", p, err)
			}
			var filePaths []string
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if ext == ".yaml" || ext == ".yml" {
					filePaths = append(filePaths, filepath.Join(p, e.Name()))
				}
			}
			sort.Strings(filePaths)
			if len(filePaths) == 0 {
				return nil, fmt.Errorf("directory %s contains no .yaml/.yml files", p)
			}
			for _, fp := range filePaths {
				data, err := os.ReadFile(fp)
				if err != nil {
					return nil, fmt.Errorf("read %s: %w", fp, err)
				}
				if err := processBytes(fp, data); err != nil {
					return nil, err
				}
			}
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		if err := processBytes(p, data); err != nil {
			return nil, err
		}
	}
	if bundle.total() == 0 {
		return nil, fmt.Errorf("no DoOps manifest documents found in input")
	}
	return bundle, nil
}

func normalizeCredentialYAML(source string, doc credentialYAMLDoc) (normalizedCredentialSpec, error) {
	name := strings.TrimSpace(doc.Metadata.Name)
	if !developmentCredentialRefPattern.MatchString(name) {
		return normalizedCredentialSpec{}, fmt.Errorf("%s: invalid Credential metadata.name %q (must be lowercase resource name)", source, name)
	}
	scope := strings.TrimSpace(doc.Spec.Scope)
	if scope == "" {
		scope = "platform"
	}
	if !validCredScopes[scope] {
		return normalizedCredentialSpec{}, fmt.Errorf("%s: invalid spec.scope %q (want platform|personal)", source, scope)
	}
	credType := strings.TrimSpace(doc.Spec.Type)
	if credType == "dockerRegistry" {
		fmt.Fprintf(os.Stderr, "warning: %s: spec.type \"dockerRegistry\" is deprecated; normalized to \"registry\" (please update manifest)\n", source)
		credType = "registry"
	}
	if !validCredTypes[credType] {
		return normalizedCredentialSpec{}, fmt.Errorf("%s: invalid spec.type %q", source, credType)
	}
	grants := make([]credentialGrantScope, 0, len(doc.Spec.Grants))
	for i, g := range doc.Spec.Grants {
		if strings.TrimSpace(g.Target.Cluster) == "" || strings.TrimSpace(g.Target.Instance) == "" {
			return normalizedCredentialSpec{}, fmt.Errorf("%s: spec.grants[%d].target is required", source, i)
		}
		use := strings.TrimSpace(g.Use)
		if use == "" {
			return normalizedCredentialSpec{}, fmt.Errorf("%s: spec.grants[%d].use is required", source, i)
		}
		var keys []string
		for _, k := range g.RequiredKeys {
			k = strings.TrimSpace(k)
			if !credKeyNamePattern.MatchString(k) {
				return normalizedCredentialSpec{}, fmt.Errorf("%s: spec.grants[%d].required_keys entry %q is invalid (key names only, no values)", source, i, k)
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sc := credentialGrantScope{
			Cluster:         strings.TrimSpace(g.Target.Cluster),
			Instance:        strings.TrimSpace(g.Target.Instance),
			Namespace:       strings.TrimSpace(g.Namespace),
			Use:             use,
			DatabaseAssetID: strings.TrimSpace(g.DatabaseAssetID),
			EnvironmentID:   strings.TrimSpace(g.EnvironmentID),
			DatabaseEngine:  strings.TrimSpace(g.DatabaseEngine),
			DatabaseName:    strings.TrimSpace(g.DatabaseName),
			ImageRepository: strings.TrimSpace(g.ImageRepository),
			ImageDigest:     strings.TrimSpace(g.ImageDigest),
			HelmRelease:     strings.TrimSpace(g.HelmRelease),
			HelmChart:       strings.TrimSpace(g.HelmChart),
			RequiredKeys:    keys,
		}
		if g.Workload != nil {
			sc.Workload = credentialGrantWorkload{
				Kind: strings.TrimSpace(g.Workload.Kind),
				Name: strings.TrimSpace(g.Workload.Name),
			}
		}
		grants = append(grants, sc)
	}
	return normalizedCredentialSpec{
		Source: source,
		Name:   name,
		Scope:  scope,
		Type:   credType,
		Grants: grants,
	}, nil
}

func normalizeMachineYAML(source string, doc machineYAMLDoc) (normalizedMachineSpec, error) {
	id := strings.TrimSpace(doc.Metadata.ID)
	name := strings.TrimSpace(doc.Metadata.Name)
	kind := strings.TrimSpace(doc.Spec.Kind)
	if id == "" || name == "" || kind == "" {
		return normalizedMachineSpec{}, fmt.Errorf("%s: Machine requires metadata.id, metadata.name, and spec.kind", source)
	}
	var cluster, instance string
	if doc.Spec.Target != nil {
		cluster = strings.TrimSpace(doc.Spec.Target.Cluster)
		instance = strings.TrimSpace(doc.Spec.Target.Instance)
	}
	var sshSpec *machineYAMLSSH
	if doc.Spec.SSH != nil {
		credName := strings.TrimSpace(doc.Spec.SSH.Credential)
		if credName == "" {
			return normalizedMachineSpec{}, fmt.Errorf("%s: spec.ssh.credential is required when spec.ssh is set", source)
		}
		if !developmentCredentialRefPattern.MatchString(credName) {
			return normalizedMachineSpec{}, fmt.Errorf("%s: spec.ssh.credential %q must be a managed credential name", source, credName)
		}
		if doc.Spec.SSH.Port < 0 || doc.Spec.SSH.Port > 65535 {
			return normalizedMachineSpec{}, fmt.Errorf("%s: spec.ssh.port must be 1..65535", source)
		}
		cp := &machineYAMLSSH{
			Credential: credName,
			Username:   strings.TrimSpace(doc.Spec.SSH.Username),
			Port:       doc.Spec.SSH.Port,
		}
		if doc.Spec.SSH.Target != nil {
			cp.Target = &cliMonitorTargetRef{
				Cluster:  strings.TrimSpace(doc.Spec.SSH.Target.Cluster),
				Instance: strings.TrimSpace(doc.Spec.SSH.Target.Instance),
			}
		}
		sshSpec = cp
	}
	return normalizedMachineSpec{
		Source:      source,
		AssetID:     id,
		Name:        name,
		Kind:        kind,
		Address:     strings.TrimSpace(doc.Spec.Address),
		CPUCount:    doc.Spec.CPUCount,
		MemoryGiB:   doc.Spec.MemoryGiB,
		DiskGiB:     doc.Spec.DiskGiB,
		HostAssetID: strings.TrimSpace(doc.Spec.HostAssetID),
		Cluster:     cluster,
		Instance:    instance,
		Tags:        cleanStringList(doc.Spec.Tags),
		SSH:         sshSpec,
	}, nil
}

func normalizeBusinessSystemYAML(source string, doc businessSystemYAMLDoc) (normalizedBusinessSystemSpec, error) {
	id := strings.TrimSpace(doc.Metadata.ID)
	name := strings.TrimSpace(doc.Metadata.Name)
	if id == "" || name == "" {
		return normalizedBusinessSystemSpec{}, fmt.Errorf("%s: BusinessSystem requires metadata.id and metadata.name", source)
	}
	active := true
	if doc.Spec.Active != nil {
		active = *doc.Spec.Active
	}
	sites := make([]cliBusinessWebsite, 0, len(doc.Spec.Websites))
	for i, w := range doc.Spec.Websites {
		wName := strings.TrimSpace(w.Name)
		if wName == "" {
			return normalizedBusinessSystemSpec{}, fmt.Errorf("%s: spec.websites[%d].name is required", source, i)
		}
		norm, err := normalizeWebsiteURL(w.URL)
		if err != nil {
			return normalizedBusinessSystemSpec{}, fmt.Errorf("%s: spec.websites[%d].url: %w", source, i, err)
		}
		var cluster, instance string
		if w.Target != nil {
			cluster = strings.TrimSpace(w.Target.Cluster)
			instance = strings.TrimSpace(w.Target.Instance)
		}
		tags := cleanStringList(w.Tags)
		if len(tags) == 0 {
			tags = nil
		}
		sites = append(sites, cliBusinessWebsite{
			Name:        wName,
			Environment: strings.TrimSpace(w.Environment),
			Scheme:      norm.Scheme,
			Domain:      norm.Domain,
			Path:        norm.Path,
			Cluster:     cluster,
			Instance:    instance,
			Tags:        tags,
		})
	}
	return normalizedBusinessSystemSpec{
		Source:   source,
		AssetID:  id,
		Name:     name,
		Owner:    strings.TrimSpace(doc.Spec.Owner),
		Active:   active,
		Websites: sites,
	}, nil
}

func normalizeCatalogYAML(source string, doc catalogAssetYAMLDoc) (normalizedCatalogSpec, error) {
	name := strings.TrimSpace(doc.Metadata.Name)
	if name == "" {
		return normalizedCatalogSpec{}, fmt.Errorf("%s: CatalogAsset metadata.name is required", source)
	}
	kind, err := validateCatalogKindArg(doc.Spec.Kind)
	if err != nil {
		return normalizedCatalogSpec{}, fmt.Errorf("%s: %w", source, err)
	}
	if len(doc.Spec.Details) == 0 {
		return normalizedCatalogSpec{}, fmt.Errorf("%s: CatalogAsset spec.details must be non-empty", source)
	}
	details := make(map[string]string, len(doc.Spec.Details))
	for k, v := range doc.Spec.Details {
		k = strings.TrimSpace(k)
		if k == "" {
			return normalizedCatalogSpec{}, fmt.Errorf("%s: CatalogAsset spec.details contains empty key", source)
		}
		details[k] = strings.TrimSpace(v)
	}
	var cluster, instance string
	if doc.Spec.Target != nil {
		cluster = strings.TrimSpace(doc.Spec.Target.Cluster)
		instance = strings.TrimSpace(doc.Spec.Target.Instance)
	}
	return normalizedCatalogSpec{
		Source:      source,
		ID:          strings.TrimSpace(doc.Metadata.ID),
		Name:        name,
		Kind:        kind,
		Environment: strings.TrimSpace(doc.Spec.Environment),
		Cluster:     cluster,
		Instance:    instance,
		Details:     details,
	}, nil
}

// ── Gateway metadata fetch helpers ──────────────────────────────────────────

type liveCredentialMeta struct {
	Resource     credentialResource
	ActiveGrants []credentialGrant
	HasActiveVer bool
}

func fetchLiveCredentialsMeta(gateway, token string) ([]liveCredentialMeta, error) {
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/credentials", url.Values{"view": {"managed"}}, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Credentials []credentialResource `json:"credentials"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode /v1/credentials: %w", err)
	}
	active := make([]credentialResource, 0, len(resp.Credentials))
	for _, c := range resp.Credentials {
		if c.State == "revoked" || c.State == "revoking" {
			continue
		}
		active = append(active, c)
	}
	out := make([]liveCredentialMeta, len(active))
	var (
		wg       sync.WaitGroup
		sem      = make(chan struct{}, exportFetchConcurrency)
		firstErr error
		errMu    sync.Mutex
	)
	for i, c := range active {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, cred credentialResource) {
			defer wg.Done()
			defer func() { <-sem }()
			gRaw, gErr := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/credentials/"+url.PathEscape(cred.ID)+"/grants", nil, nil)
			if gErr != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("fetch grants for %s: %w", cred.Name, gErr)
				}
				errMu.Unlock()
				return
			}
			var gResp struct {
				Grants []credentialGrant `json:"grants"`
			}
			_ = json.Unmarshal(gRaw, &gResp)
			var activeGrants []credentialGrant
			for _, g := range gResp.Grants {
				if g.State == "active" {
					activeGrants = append(activeGrants, g)
				}
			}

			vRaw, vErr := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/credentials/"+url.PathEscape(cred.ID)+"/versions", nil, nil)
			hasActiveVer := false
			if vErr == nil {
				var vResp struct {
					Versions []credentialVersion `json:"versions"`
				}
				if json.Unmarshal(vRaw, &vResp) == nil {
					for _, v := range vResp.Versions {
						if v.State == "active" {
							hasActiveVer = true
							break
						}
					}
				}
			}
			out[idx] = liveCredentialMeta{
				Resource:     cred,
				ActiveGrants: activeGrants,
				HasActiveVer: hasActiveVer,
			}
		}(i, c)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func discoverCatalogKinds(gateway, token string) []string {
	kinds := []string{"database", "image", "repository"}
	seen := map[string]bool{"database": true, "image": true, "repository": true}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/plugins", nil, nil)
	if err != nil {
		return kinds
	}
	var resp struct {
		Plugins []struct {
			SkillSlug string `json:"skill_slug"`
			Manifest  *struct {
				CatalogSchemas []struct {
					Key string `json:"key"`
				} `json:"catalog_schemas"`
			} `json:"manifest"`
		} `json:"plugins"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return kinds
	}
	for _, p := range resp.Plugins {
		if p.SkillSlug == "" || p.Manifest == nil {
			continue
		}
		for _, cs := range p.Manifest.CatalogSchemas {
			if strings.TrimSpace(cs.Key) == "" {
				continue
			}
			k := "plugin:" + p.SkillSlug + ":" + strings.TrimSpace(cs.Key)
			if !seen[k] {
				seen[k] = true
				kinds = append(kinds, k)
			}
		}
	}
	sort.Strings(kinds[3:])
	return kinds
}

// ── Diff helpers ────────────────────────────────────────────────────────────

func grantScopeCanonicalKey(sc credentialGrantScope) string {
	keys := append([]string(nil), sc.RequiredKeys...)
	sort.Strings(keys)
	return strings.Join([]string{
		strings.TrimSpace(sc.Cluster),
		strings.TrimSpace(sc.Instance),
		strings.TrimSpace(sc.Namespace),
		strings.TrimSpace(sc.Use),
		strings.TrimSpace(sc.Workload.Kind),
		strings.TrimSpace(sc.Workload.Name),
		strings.TrimSpace(sc.DatabaseAssetID),
		strings.TrimSpace(sc.EnvironmentID),
		strings.TrimSpace(sc.DatabaseEngine),
		strings.TrimSpace(sc.DatabaseName),
		strings.TrimSpace(sc.ImageRepository),
		strings.TrimSpace(sc.ImageDigest),
		strings.TrimSpace(sc.HelmRelease),
		strings.TrimSpace(sc.HelmChart),
		strings.Join(keys, ","),
	}, "|")
}

func equalStringSets(a, b []string) bool {
	sa := cleanStringList(a)
	sb := cleanStringList(b)
	sort.Strings(sa)
	sort.Strings(sb)
	return equalStringSlices(sa, sb)
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func equalFloat64Ptr(a, b *float64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func machineDiffFields(existing cliMachineDetail, want normalizedMachineSpec) (metaChanges []string, sshChanged bool) {
	if strings.TrimSpace(existing.Name) != want.Name {
		metaChanges = append(metaChanges, "name")
	}
	if strings.TrimSpace(existing.Kind) != want.Kind {
		metaChanges = append(metaChanges, "kind")
	}
	if strings.TrimSpace(existing.Address) != want.Address {
		metaChanges = append(metaChanges, "address")
	}
	if !equalInt64Ptr(existing.CPUCount, want.CPUCount) {
		metaChanges = append(metaChanges, "cpu_count")
	}
	if !equalFloat64Ptr(existing.MemoryGiB, want.MemoryGiB) {
		metaChanges = append(metaChanges, "memory_gib")
	}
	if !equalFloat64Ptr(existing.DiskGiB, want.DiskGiB) {
		metaChanges = append(metaChanges, "disk_gib")
	}
	if strings.TrimSpace(existing.HostAssetID) != want.HostAssetID {
		metaChanges = append(metaChanges, "host_asset_id")
	}
	if strings.TrimSpace(existing.Cluster) != want.Cluster || strings.TrimSpace(existing.Instance) != want.Instance {
		metaChanges = append(metaChanges, "target")
	}
	if !equalStringSets(existing.Tags, want.Tags) {
		metaChanges = append(metaChanges, "tags")
	}
	curSSH := existing.SSHCredential
	hasCurSSH := curSSH != nil && (strings.TrimSpace(curSSH.CredentialID) != "" || strings.TrimSpace(curSSH.CredentialName) != "")
	if want.SSH == nil {
		if hasCurSSH {
			sshChanged = true
		}
	} else {
		if !hasCurSSH {
			sshChanged = true
		} else {
			wantCluster, wantInstance := "", ""
			if want.SSH.Target != nil {
				wantCluster = want.SSH.Target.Cluster
				wantInstance = want.SSH.Target.Instance
			}
			curPort := curSSH.SSHPort
			wantPort := want.SSH.Port
			if wantPort == 0 {
				wantPort = curPort
			}
			if strings.TrimSpace(curSSH.CredentialName) != want.SSH.Credential ||
				(want.SSH.Username != "" && strings.TrimSpace(curSSH.Username) != want.SSH.Username) ||
				curPort != wantPort ||
				(wantCluster != "" && (strings.TrimSpace(curSSH.Cluster) != wantCluster || strings.TrimSpace(curSSH.Instance) != wantInstance)) {
				sshChanged = true
			}
		}
	}
	return metaChanges, sshChanged
}

func businessSystemDiffFields(existing cliBusinessSystem, want normalizedBusinessSystemSpec) []string {
	var changes []string
	if strings.TrimSpace(existing.Name) != want.Name {
		changes = append(changes, "name")
	}
	if strings.TrimSpace(existing.Owner) != want.Owner {
		changes = append(changes, "owner")
	}
	if existing.Active != want.Active {
		changes = append(changes, "active")
	}
	if !equalBusinessWebsites(existing.Websites, want.Websites) {
		changes = append(changes, "websites")
	}
	return changes
}

func canonicalWebsiteKey(w cliBusinessWebsite) string {
	p := strings.TrimSpace(w.Path)
	if p == "" {
		p = "/"
	}
	return strings.ToLower(strings.TrimSpace(w.Scheme)) + "://" + strings.ToLower(strings.TrimSpace(w.Domain)) + p
}

func equalBusinessWebsites(a, b []cliBusinessWebsite) bool {
	if len(a) != len(b) {
		return false
	}
	norm := func(list []cliBusinessWebsite) []cliBusinessWebsite {
		out := make([]cliBusinessWebsite, len(list))
		for i, w := range list {
			w.Name = strings.TrimSpace(w.Name)
			w.Environment = strings.TrimSpace(w.Environment)
			w.Scheme = strings.ToLower(strings.TrimSpace(w.Scheme))
			w.Domain = strings.ToLower(strings.TrimSpace(w.Domain))
			w.Path = strings.TrimSpace(w.Path)
			if w.Path == "" {
				w.Path = "/"
			}
			w.Cluster = strings.TrimSpace(w.Cluster)
			w.Instance = strings.TrimSpace(w.Instance)
			tags := cleanStringList(w.Tags)
			sort.Strings(tags)
			if len(tags) == 0 {
				tags = nil
			}
			w.Tags = tags
			out[i] = w
		}
		sort.Slice(out, func(i, j int) bool {
			return canonicalWebsiteKey(out[i]) < canonicalWebsiteKey(out[j])
		})
		return out
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

func catalogDiffFields(existing cliCatalogRow, want normalizedCatalogSpec) []string {
	var changes []string
	if strings.TrimSpace(existing.Name) != want.Name {
		changes = append(changes, "name")
	}
	if strings.TrimSpace(existing.Environment) != want.Environment {
		changes = append(changes, "environment")
	}
	if strings.TrimSpace(existing.Cluster) != want.Cluster || strings.TrimSpace(existing.Instance) != want.Instance {
		changes = append(changes, "target")
	}
	if !equalStringMaps(existing.Details, want.Details) {
		changes = append(changes, "details")
	}
	return changes
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || strings.TrimSpace(v) != strings.TrimSpace(bv) {
			return false
		}
	}
	return true
}

// ── Top-level commands: doops apply / doops diff / doops export ─────────────

func runStateApplyCommand(args []string, servers []Server, configErr error, out io.Writer, forceDryRun bool) error {
	cmdName := "apply"
	usage := stateApplyUsage
	if forceDryRun {
		cmdName = "diff"
		usage = stateDiffUsage
	}
	f := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	f.Usage = func() { _, _ = fmt.Fprint(f.Output(), usage) }
	target := f.String("target", "", "Configured route selecting the Gateway")
	var files stringListFlag
	f.Var(&files, "f", "YAML file, directory, or '-' for stdin (repeatable)")
	f.Var(&files, "file", "Alias for -f")
	dryRunFlag := false
	if !forceDryRun {
		f.BoolVar(&dryRunFlag, "dry-run", false, "Preview plan without writing")
	}
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if len(files) == 0 {
		return fmt.Errorf("-f <file|dir|-> is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	bundle, err := loadStateManifestFiles(files)
	if err != nil {
		return err
	}
	dryRun := forceDryRun || dryRunFlag

	summary := map[string]int{"total": bundle.total(), "create": 0, "update": 0, "unchanged": 0}
	items := make([]map[string]any, 0, bundle.total())
	needsPayload := make([]map[string]any, 0)

	// Shared credential name -> ID lookup (populated from live Gateway + Stage 1 creations).
	credIDByName := map[string]string{}
	plannedCredNames := map[string]bool{}
	var liveCreds []liveCredentialMeta
	if len(bundle.Credentials) > 0 || len(bundle.Machines) > 0 {
		liveCreds, err = fetchLiveCredentialsMeta(gateway, token)
		if err != nil {
			return err
		}
		for _, c := range liveCreds {
			credIDByName[c.Resource.Name] = c.Resource.ID
		}
	}

	// Stage 1: Credential (zero-plaintext metadata + grants)
	if len(bundle.Credentials) > 0 {
		liveByName := make(map[string]liveCredentialMeta, len(liveCreds))
		for _, c := range liveCreds {
			liveByName[c.Resource.Name] = c
		}
		for _, spec := range bundle.Credentials {
			plannedCredNames[spec.Name] = true
			live, exists := liveByName[spec.Name]
			if !exists {
				summary["create"]++
				entry := map[string]any{
					"kind":           kindCredential,
					"source":         spec.Source,
					"name":           spec.Name,
					"op":             "create",
					"grants_to_add":  len(spec.Grants),
					"payload_status": "needs_payload",
				}
				if !dryRun {
					reqRaw, _ := json.Marshal(map[string]any{
						"name":  spec.Name,
						"scope": spec.Scope,
						"type":  spec.Type,
					})
					cRaw, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/credentials", nil, reqRaw)
					if err != nil {
						return fmt.Errorf("apply %s (create Credential %q): %w", spec.Source, spec.Name, err)
					}
					var created credentialResource
					if err := json.Unmarshal(cRaw, &created); err != nil || created.ID == "" {
						return fmt.Errorf("apply %s: invalid create credential response", spec.Source)
					}
					credIDByName[spec.Name] = created.ID
					entry["id"] = created.ID
					for _, g := range spec.Grants {
						gRaw, _ := json.Marshal(map[string]any{"scope": g})
						if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/credentials/"+url.PathEscape(created.ID)+"/grants", nil, gRaw); err != nil {
							return fmt.Errorf("apply %s (grant Credential %q on %s/%s): %w", spec.Source, spec.Name, g.Cluster, g.Instance, err)
						}
					}
					nextCmd := fmt.Sprintf("doops -session cred-init credential configure --target %s --id %s", strings.TrimSpace(*target), created.ID)
					entry["next"] = nextCmd
					needsPayload = append(needsPayload, map[string]any{"name": spec.Name, "id": created.ID, "next": nextCmd})
				} else {
					needsPayload = append(needsPayload, map[string]any{"name": spec.Name, "status": "will_need_payload_after_create"})
				}
				items = append(items, entry)
				continue
			}
			if live.Resource.Scope != spec.Scope || live.Resource.Type != spec.Type {
				return fmt.Errorf("credential_immutable_mismatch: %s (%q) exists with scope=%s type=%s (manifest wants scope=%s type=%s)",
					spec.Source, spec.Name, live.Resource.Scope, live.Resource.Type, spec.Scope, spec.Type)
			}
			existingGrantKeys := map[string]bool{}
			for _, g := range live.ActiveGrants {
				existingGrantKeys[grantScopeCanonicalKey(g.Scope)] = true
			}
			var missingGrants []credentialGrantScope
			for _, g := range spec.Grants {
				if !existingGrantKeys[grantScopeCanonicalKey(g)] {
					missingGrants = append(missingGrants, g)
				}
			}
			payloadStatus := "ready"
			if !live.HasActiveVer {
				payloadStatus = "needs_payload"
				nextCmd := fmt.Sprintf("doops -session cred-init credential configure --target %s --id %s", strings.TrimSpace(*target), live.Resource.ID)
				needsPayload = append(needsPayload, map[string]any{"name": spec.Name, "id": live.Resource.ID, "next": nextCmd})
			}
			if len(missingGrants) == 0 {
				summary["unchanged"]++
				items = append(items, map[string]any{
					"kind":           kindCredential,
					"source":         spec.Source,
					"id":             live.Resource.ID,
					"name":           spec.Name,
					"op":             "unchanged",
					"payload_status": payloadStatus,
				})
				continue
			}
			summary["update"]++
			if !dryRun {
				for _, g := range missingGrants {
					gRaw, _ := json.Marshal(map[string]any{"scope": g})
					if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/credentials/"+url.PathEscape(live.Resource.ID)+"/grants", nil, gRaw); err != nil {
						return fmt.Errorf("apply %s (grant Credential %q on %s/%s): %w", spec.Source, spec.Name, g.Cluster, g.Instance, err)
					}
				}
			}
			items = append(items, map[string]any{
				"kind":           kindCredential,
				"source":         spec.Source,
				"id":             live.Resource.ID,
				"name":           spec.Name,
				"op":             "update",
				"changes":        []string{"grants"},
				"grants_added":   len(missingGrants),
				"payload_status": payloadStatus,
			})
		}
	}

	// Stage 2: Machine (inventory + portable credential-name SSH binding)
	if len(bundle.Machines) > 0 {
		liveMachines, err := fetchMachinesDetail(gateway, token, nil)
		if err != nil {
			return err
		}
		machineByID := make(map[string]cliMachineDetail, len(liveMachines))
		for _, m := range liveMachines {
			machineByID[m.AssetID] = m
		}
		for _, spec := range bundle.Machines {
			// Pre-validate SSH credential name resolves cleanly.
			var resolvedCredID string
			if spec.SSH != nil {
				if cid, ok := credIDByName[spec.SSH.Credential]; ok {
					resolvedCredID = cid
				} else if !(dryRun && plannedCredNames[spec.SSH.Credential]) {
					return fmt.Errorf("%s: machine %q references unknown credential %q (declare it in Credential YAML or create it first)", spec.Source, spec.AssetID, spec.SSH.Credential)
				}
			}

			existing, exists := machineByID[spec.AssetID]
			writeInput := cliMachineWriteInput{
				AssetID:     spec.AssetID,
				Name:        spec.Name,
				Kind:        spec.Kind,
				Address:     spec.Address,
				CPUCount:    spec.CPUCount,
				MemoryGiB:   spec.MemoryGiB,
				DiskGiB:     spec.DiskGiB,
				HostAssetID: spec.HostAssetID,
				Cluster:     spec.Cluster,
				Instance:    spec.Instance,
				Tags:        spec.Tags,
			}
			if !exists {
				summary["create"]++
				if !dryRun {
					reqRaw, _ := json.Marshal(map[string]any{"action": "create", "machine": writeInput})
					if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, reqRaw); err != nil {
						return fmt.Errorf("apply %s (create Machine %q): %w", spec.Source, spec.AssetID, err)
					}
					if spec.SSH != nil {
						if err := applyMachineSSHBinding(gateway, token, spec.AssetID, resolvedCredID, spec.SSH); err != nil {
							return fmt.Errorf("apply %s (bind SSH for Machine %q): %w", spec.Source, spec.AssetID, err)
						}
					}
				}
				items = append(items, map[string]any{
					"kind":   kindMachine,
					"source": spec.Source,
					"id":     spec.AssetID,
					"name":   spec.Name,
					"op":     "create",
				})
				continue
			}

			metaChanges, sshChanged := machineDiffFields(existing, spec)
			if len(metaChanges) == 0 && !sshChanged {
				summary["unchanged"]++
				items = append(items, map[string]any{
					"kind":   kindMachine,
					"source": spec.Source,
					"id":     spec.AssetID,
					"name":   spec.Name,
					"op":     "unchanged",
				})
				continue
			}
			changes := append([]string(nil), metaChanges...)
			if sshChanged {
				changes = append(changes, "ssh")
			}
			summary["update"]++
			if !dryRun {
				if len(metaChanges) > 0 {
					reqRaw, _ := json.Marshal(map[string]any{
						"action":            "update",
						"expected_revision": existing.Revision,
						"machine":           writeInput,
					})
					if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, reqRaw); err != nil {
						return fmt.Errorf("apply %s (update Machine %q): %w", spec.Source, spec.AssetID, err)
					}
				}
				if sshChanged {
					if spec.SSH == nil {
						uRaw, _ := json.Marshal(map[string]any{"action": "unbind_credential", "asset_ids": []string{spec.AssetID}})
						if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, uRaw); err != nil {
							return fmt.Errorf("apply %s (unbind SSH for Machine %q): %w", spec.Source, spec.AssetID, err)
						}
					} else {
						if err := applyMachineSSHBinding(gateway, token, spec.AssetID, resolvedCredID, spec.SSH); err != nil {
							return fmt.Errorf("apply %s (bind SSH for Machine %q): %w", spec.Source, spec.AssetID, err)
						}
					}
				}
			}
			items = append(items, map[string]any{
				"kind":    kindMachine,
				"source":  spec.Source,
				"id":      spec.AssetID,
				"name":    spec.Name,
				"op":      "update",
				"changes": changes,
			})
		}
	}

	// Stage 3: BusinessSystem (systems + websites + tags, preserving deployments)
	if len(bundle.Systems) > 0 {
		liveSystems, err := fetchBusinessSystems(gateway, token)
		if err != nil {
			return err
		}
		sysByID := make(map[string]cliBusinessSystem, len(liveSystems))
		for _, s := range liveSystems {
			sysByID[s.AssetID] = s
		}
		for _, spec := range bundle.Systems {
			existing, exists := sysByID[spec.AssetID]
			active := spec.Active
			sysInput := &cliBusinessSystemWriteInput{
				AssetID:  spec.AssetID,
				Name:     spec.Name,
				Owner:    spec.Owner,
				Active:   &active,
				Websites: spec.Websites,
			}
			if !exists {
				summary["create"]++
				if !dryRun {
					reqRaw, _ := json.Marshal(cliBusinessInventoryPost{Action: "create", System: sysInput})
					if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/systems", nil, reqRaw); err != nil {
						return fmt.Errorf("apply %s (create BusinessSystem %q): %w", spec.Source, spec.AssetID, err)
					}
				}
				items = append(items, map[string]any{
					"kind":   kindBusinessSystem,
					"source": spec.Source,
					"id":     spec.AssetID,
					"name":   spec.Name,
					"op":     "create",
				})
				continue
			}
			changes := businessSystemDiffFields(existing, spec)
			if len(changes) == 0 {
				summary["unchanged"]++
				items = append(items, map[string]any{
					"kind":   kindBusinessSystem,
					"source": spec.Source,
					"id":     spec.AssetID,
					"name":   spec.Name,
					"op":     "unchanged",
				})
				continue
			}
			summary["update"]++
			if !dryRun {
				rev := existing.Revision
				reqRaw, _ := json.Marshal(cliBusinessInventoryPost{Action: "update", System: sysInput, ExpectedRevision: &rev})
				if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/systems", nil, reqRaw); err != nil {
					return fmt.Errorf("apply %s (update BusinessSystem %q): %w", spec.Source, spec.AssetID, err)
				}
			}
			items = append(items, map[string]any{
				"kind":    kindBusinessSystem,
				"source":  spec.Source,
				"id":      spec.AssetID,
				"name":    spec.Name,
				"op":      "update",
				"changes": changes,
			})
		}
	}

	// Stage 4: CatalogAsset (database / image / repository / plugin:*)
	if len(bundle.Catalog) > 0 {
		liveByKind := map[string][]cliCatalogRow{}
		for _, spec := range bundle.Catalog {
			if _, loaded := liveByKind[spec.Kind]; !loaded {
				rows, err := fetchCatalogRecords(gateway, token, spec.Kind)
				if err != nil {
					return fmt.Errorf("fetch catalog kind %q: %w", spec.Kind, err)
				}
				liveByKind[spec.Kind] = rows
			}
		}
		for _, spec := range bundle.Catalog {
			rows := liveByKind[spec.Kind]
			var (
				matched cliCatalogRow
				found   bool
			)
			if spec.ID != "" {
				matched, found = findCatalogRecord(rows, spec.ID)
			}
			if !found {
				var matches []cliCatalogRow
				for _, r := range rows {
					if strings.TrimSpace(r.Name) == spec.Name &&
						strings.TrimSpace(r.Cluster) == spec.Cluster &&
						strings.TrimSpace(r.Instance) == spec.Instance {
						matches = append(matches, r)
					}
				}
				if len(matches) > 1 {
					return fmt.Errorf("ambiguous_catalog_asset: %d existing %s records match name %q on %s/%s; set metadata.id in %s",
						len(matches), spec.Kind, spec.Name, spec.Cluster, spec.Instance, spec.Source)
				}
				if len(matches) == 1 {
					matched = matches[0]
					found = true
				}
			}
			if !found {
				summary["create"]++
				if !dryRun {
					reqRaw, _ := json.Marshal(cliCatalogMutation{
						Op: "create",
						cliCatalogRow: cliCatalogRow{
							Kind:        spec.Kind,
							Name:        spec.Name,
							Environment: spec.Environment,
							Cluster:     spec.Cluster,
							Instance:    spec.Instance,
							Details:     spec.Details,
						},
					})
					if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/catalog", nil, reqRaw); err != nil {
						return fmt.Errorf("apply %s (create CatalogAsset %s/%q): %w", spec.Source, spec.Kind, spec.Name, err)
					}
				}
				items = append(items, map[string]any{
					"kind":         kindCatalogAsset,
					"catalog_kind": spec.Kind,
					"source":       spec.Source,
					"name":         spec.Name,
					"op":           "create",
				})
				continue
			}
			changes := catalogDiffFields(matched, spec)
			if len(changes) == 0 {
				summary["unchanged"]++
				items = append(items, map[string]any{
					"kind":         kindCatalogAsset,
					"catalog_kind": spec.Kind,
					"source":       spec.Source,
					"id":           matched.ID,
					"name":         spec.Name,
					"op":           "unchanged",
				})
				continue
			}
			summary["update"]++
			if !dryRun {
				reqRaw, _ := json.Marshal(cliCatalogMutation{
					Op: "update",
					cliCatalogRow: cliCatalogRow{
						ID:          matched.ID,
						Kind:        spec.Kind,
						Name:        spec.Name,
						Environment: spec.Environment,
						Cluster:     spec.Cluster,
						Instance:    spec.Instance,
						Details:     spec.Details,
						Revision:    matched.Revision,
					},
				})
				if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/catalog", nil, reqRaw); err != nil {
					return fmt.Errorf("apply %s (update CatalogAsset %q): %w", spec.Source, matched.ID, err)
				}
			}
			items = append(items, map[string]any{
				"kind":         kindCatalogAsset,
				"catalog_kind": spec.Kind,
				"source":       spec.Source,
				"id":           matched.ID,
				"name":         spec.Name,
				"op":           "update",
				"changes":      changes,
			})
		}
	}

	// Stage 5: MonitorSchedule (reuses canonical monitor_schedule_yaml logic)
	if len(bundle.Schedules) > 0 {
		existingScheds, rawResp, err := fetchMonitorSchedules(gateway, token)
		if err != nil {
			return err
		}
		defaults, _ := rawResp["defaults"].(map[string]any)
		byID := make(map[string]cliMonitorSchedule, len(existingScheds))
		byName := make(map[string][]cliMonitorSchedule, len(existingScheds))
		for _, s := range existingScheds {
			byID[s.ID] = s
			byName[s.Name] = append(byName[s.Name], s)
		}
		for _, spec := range bundle.Schedules {
			var (
				matched cliMonitorSchedule
				found   bool
			)
			if spec.ID != "" {
				matched, found = byID[spec.ID]
			} else {
				cands := byName[spec.Name]
				if len(cands) > 1 {
					return fmt.Errorf("ambiguous_schedule_name: %d existing schedules match name %q; set metadata.id in %s", len(cands), spec.Name, spec.Source)
				}
				if len(cands) == 1 {
					matched = cands[0]
					found = true
				}
			}
			if !found {
				summary["create"]++
				savedID := spec.ID
				if !dryRun {
					reqRaw, _ := json.Marshal(buildScheduleMutationPayload("create", spec.ID, spec))
					rawSave, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/schedules", nil, reqRaw)
					if err != nil {
						return fmt.Errorf("apply %s (create MonitorSchedule %q): %w", spec.Source, spec.Name, err)
					}
					var wrap struct {
						Schedule cliMonitorSchedule `json:"schedule"`
					}
					if json.Unmarshal(rawSave, &wrap) == nil && wrap.Schedule.ID != "" {
						savedID = wrap.Schedule.ID
					}
				}
				items = append(items, map[string]any{
					"kind":   kindMonitorSchedule,
					"source": spec.Source,
					"id":     savedID,
					"name":   spec.Name,
					"op":     "create",
				})
				continue
			}
			changes := scheduleDiffFields(matched, spec, defaults)
			if len(changes) == 0 {
				summary["unchanged"]++
				items = append(items, map[string]any{
					"kind":   kindMonitorSchedule,
					"source": spec.Source,
					"id":     matched.ID,
					"name":   spec.Name,
					"op":     "unchanged",
				})
				continue
			}
			summary["update"]++
			if !dryRun {
				reqRaw, _ := json.Marshal(buildScheduleMutationPayload("update", matched.ID, spec))
				if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/schedules", nil, reqRaw); err != nil {
					return fmt.Errorf("apply %s (update MonitorSchedule %q): %w", spec.Source, matched.ID, err)
				}
			}
			items = append(items, map[string]any{
				"kind":    kindMonitorSchedule,
				"source":  spec.Source,
				"id":      matched.ID,
				"name":    spec.Name,
				"op":      "update",
				"changes": changes,
			})
		}
	}

	actionName := "state.apply"
	if forceDryRun {
		actionName = "state.diff"
	}
	resp := map[string]any{
		"action":  actionName,
		"dry_run": dryRun,
		"summary": summary,
		"items":   items,
	}
	if !dryRun {
		resp["verified"] = true
	}
	if len(needsPayload) > 0 {
		resp["credentials_needing_payload"] = needsPayload
	}
	return writeJSONOutput(out, resp)
}

func applyMachineSSHBinding(gateway, token, assetID, credID string, ssh *machineYAMLSSH) error {
	payload := map[string]any{
		"action":        "bind_credential",
		"asset_ids":     []string{assetID},
		"credential_id": credID,
	}
	if ssh.Username != "" {
		payload["username"] = ssh.Username
	}
	if ssh.Port > 0 {
		payload["ssh_port"] = ssh.Port
	}
	if ssh.Target != nil && ssh.Target.Cluster != "" && ssh.Target.Instance != "" {
		payload["cluster"] = ssh.Target.Cluster
		payload["instance"] = ssh.Target.Instance
	}
	reqRaw, _ := json.Marshal(payload)
	_, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, reqRaw)
	return err
}

func parseExportKindSelection(raw string) (map[string]bool, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	allKinds := []string{"credential", "machine", "system", "catalog", "schedule"}
	if raw == "" || raw == "all" {
		out := make(map[string]bool, len(allKinds))
		for _, k := range allKinds {
			out[k] = true
		}
		return out, nil
	}
	aliases := map[string]string{
		"credential": "credential", "credentials": "credential",
		"machine": "machine", "machines": "machine",
		"system": "system", "systems": "system", "businesssystem": "system",
		"catalog": "catalog", "catalogasset": "catalog",
		"schedule": "schedule", "schedules": "schedule", "monitorschedule": "schedule",
	}
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		canon, ok := aliases[p]
		if !ok {
			return nil, fmt.Errorf("unknown --kind %q (expected all or comma-separated credential,machine,system,catalog,schedule)", p)
		}
		out[canon] = true
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--kind selection is empty")
	}
	return out, nil
}

func encodeYAMLDocs(docs []any) ([]byte, error) {
	var buf bytes.Buffer
	for i, doc := range docs {
		if i > 0 {
			buf.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(doc); err != nil {
			return nil, err
		}
		_ = enc.Close()
	}
	return buf.Bytes(), nil
}

func runStateExportCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("export", flag.ContinueOnError)
	f.Usage = func() { _, _ = fmt.Fprint(f.Output(), stateExportUsage) }
	target := f.String("target", "", "Configured route selecting the Gateway")
	kindArg := f.String("kind", "all", "Resource kinds to export: all or comma-separated credential,machine,system,catalog,schedule")
	var tags stringListFlag
	f.Var(&tags, "tag", "Optional tag filter applied to machines (repeatable)")
	outDir := f.String("out-dir", "", "Write one YAML file per kind into this directory")
	outFile := f.String("out", "", "Write combined multi-doc YAML into one file (mutually exclusive with --out-dir)")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if strings.TrimSpace(*outDir) != "" && strings.TrimSpace(*outFile) != "" {
		return fmt.Errorf("choose either --out-dir or --out, not both")
	}
	selected, err := parseExportKindSelection(*kindArg)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}

	type kindSection struct {
		fileName string
		key      string
		docs     []any
	}
	var sections []kindSection

	if selected["credential"] {
		creds, err := fetchLiveCredentialsMeta(gateway, token)
		if err != nil {
			return err
		}
		sort.Slice(creds, func(i, j int) bool { return creds[i].Resource.Name < creds[j].Resource.Name })
		docs := make([]any, 0, len(creds))
		for _, c := range creds {
			grants := make([]credentialYAMLGrant, 0, len(c.ActiveGrants))
			for _, g := range c.ActiveGrants {
				keys := append([]string(nil), g.Scope.RequiredKeys...)
				sort.Strings(keys)
				yg := credentialYAMLGrant{
					Target:          cliMonitorTargetRef{Cluster: g.Scope.Cluster, Instance: g.Scope.Instance},
					Namespace:       g.Scope.Namespace,
					Use:             g.Scope.Use,
					RequiredKeys:    keys,
					DatabaseAssetID: g.Scope.DatabaseAssetID,
					EnvironmentID:   g.Scope.EnvironmentID,
					DatabaseEngine:  g.Scope.DatabaseEngine,
					DatabaseName:    g.Scope.DatabaseName,
					ImageRepository: g.Scope.ImageRepository,
					ImageDigest:     g.Scope.ImageDigest,
					HelmRelease:     g.Scope.HelmRelease,
					HelmChart:       g.Scope.HelmChart,
				}
				if g.Scope.Workload.Kind != "" || g.Scope.Workload.Name != "" {
					yg.Workload = &credentialYAMLWorkload{Kind: g.Scope.Workload.Kind, Name: g.Scope.Workload.Name}
				}
				grants = append(grants, yg)
			}
			sort.Slice(grants, func(i, j int) bool {
				return grants[i].Target.Cluster+"/"+grants[i].Target.Instance+"/"+grants[i].Use <
					grants[j].Target.Cluster+"/"+grants[j].Target.Instance+"/"+grants[j].Use
			})
			docs = append(docs, credentialYAMLDoc{
				APIVersion: stateAPIVersion,
				Kind:       kindCredential,
				Metadata:   credentialYAMLMetadata{Name: c.Resource.Name},
				Spec:       credentialYAMLSpec{Scope: c.Resource.Scope, Type: c.Resource.Type, Grants: grants},
			})
		}
		sections = append(sections, kindSection{"credentials.yaml", "credentials", docs})
	}

	if selected["machine"] {
		machines, err := fetchMachinesDetail(gateway, token, tags)
		if err != nil {
			return err
		}
		sort.Slice(machines, func(i, j int) bool { return machines[i].AssetID < machines[j].AssetID })
		docs := make([]any, 0, len(machines))
		for _, m := range machines {
			spec := machineYAMLSpec{
				Kind:        m.Kind,
				Address:     m.Address,
				CPUCount:    m.CPUCount,
				MemoryGiB:   m.MemoryGiB,
				DiskGiB:     m.DiskGiB,
				HostAssetID: m.HostAssetID,
			}
			if m.Cluster != "" && m.Instance != "" {
				spec.Target = &cliMonitorTargetRef{Cluster: m.Cluster, Instance: m.Instance}
			}
			if len(m.Tags) > 0 {
				tCopy := cleanStringList(m.Tags)
				sort.Strings(tCopy)
				spec.Tags = tCopy
			}
			if m.SSHCredential != nil && strings.TrimSpace(m.SSHCredential.CredentialName) != "" {
				ssh := &machineYAMLSSH{
					Credential: strings.TrimSpace(m.SSHCredential.CredentialName),
					Username:   strings.TrimSpace(m.SSHCredential.Username),
					Port:       m.SSHCredential.SSHPort,
				}
				if strings.TrimSpace(m.SSHCredential.Cluster) != "" && strings.TrimSpace(m.SSHCredential.Instance) != "" {
					ssh.Target = &cliMonitorTargetRef{
						Cluster:  strings.TrimSpace(m.SSHCredential.Cluster),
						Instance: strings.TrimSpace(m.SSHCredential.Instance),
					}
				}
				spec.SSH = ssh
			}
			docs = append(docs, machineYAMLDoc{
				APIVersion: stateAPIVersion,
				Kind:       kindMachine,
				Metadata:   machineYAMLMetadata{ID: m.AssetID, Name: m.Name},
				Spec:       spec,
			})
		}
		sections = append(sections, kindSection{"machines.yaml", "machines", docs})
	}

	if selected["system"] {
		systems, err := fetchBusinessSystems(gateway, token)
		if err != nil {
			return err
		}
		sort.Slice(systems, func(i, j int) bool { return systems[i].AssetID < systems[j].AssetID })
		docs := make([]any, 0, len(systems))
		for _, s := range systems {
			active := s.Active
			sites := make([]businessSystemYAMLWebsite, 0, len(s.Websites))
			for _, w := range s.Websites {
				yw := businessSystemYAMLWebsite{
					Name:        w.Name,
					URL:         canonicalWebsiteKey(w),
					Environment: w.Environment,
				}
				if w.Cluster != "" && w.Instance != "" {
					yw.Target = &cliMonitorTargetRef{Cluster: w.Cluster, Instance: w.Instance}
				}
				if len(w.Tags) > 0 {
					tCopy := cleanStringList(w.Tags)
					sort.Strings(tCopy)
					yw.Tags = tCopy
				}
				sites = append(sites, yw)
			}
			sort.Slice(sites, func(i, j int) bool { return sites[i].URL < sites[j].URL })
			docs = append(docs, businessSystemYAMLDoc{
				APIVersion: stateAPIVersion,
				Kind:       kindBusinessSystem,
				Metadata:   businessSystemYAMLMetadata{ID: s.AssetID, Name: s.Name},
				Spec:       businessSystemYAMLSpec{Owner: s.Owner, Active: &active, Websites: sites},
			})
		}
		sections = append(sections, kindSection{"systems.yaml", "systems", docs})
	}

	if selected["catalog"] {
		catalogKinds := discoverCatalogKinds(gateway, token)
		var docs []any
		for _, ck := range catalogKinds {
			rows, err := fetchCatalogRecords(gateway, token, ck)
			if err != nil {
				continue
			}
			sort.Slice(rows, func(i, j int) bool {
				ki := rows[i].Cluster + "/" + rows[i].Instance + "/" + rows[i].Name + "/" + rows[i].ID
				kj := rows[j].Cluster + "/" + rows[j].Instance + "/" + rows[j].Name + "/" + rows[j].ID
				return ki < kj
			})
			for _, r := range rows {
				spec := catalogAssetYAMLSpec{
					Kind:        r.Kind,
					Environment: r.Environment,
					Details:     r.Details,
				}
				if r.Cluster != "" && r.Instance != "" {
					spec.Target = &cliMonitorTargetRef{Cluster: r.Cluster, Instance: r.Instance}
				}
				docs = append(docs, catalogAssetYAMLDoc{
					APIVersion: stateAPIVersion,
					Kind:       kindCatalogAsset,
					Metadata:   catalogAssetYAMLMetadata{ID: r.ID, Name: r.Name},
					Spec:       spec,
				})
			}
		}
		sections = append(sections, kindSection{"catalog.yaml", "catalog", docs})
	}

	if selected["schedule"] {
		scheds, rawResp, err := fetchMonitorSchedules(gateway, token)
		if err != nil {
			return err
		}
		defaults, _ := rawResp["defaults"].(map[string]any)
		sort.Slice(scheds, func(i, j int) bool { return scheds[i].ID < scheds[j].ID })
		docs := make([]any, 0, len(scheds))
		for _, s := range scheds {
			docs = append(docs, scheduleToYAMLDoc(s, defaults))
		}
		sections = append(sections, kindSection{"schedules.yaml", "schedules", docs})
	}

	if dir := strings.TrimSpace(*outDir); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", dir, err)
		}
		counts := map[string]int{}
		filesWritten := []string{}
		for _, sec := range sections {
			counts[sec.key] = len(sec.docs)
			if len(sec.docs) == 0 {
				continue
			}
			encoded, err := encodeYAMLDocs(sec.docs)
			if err != nil {
				return err
			}
			dest := filepath.Join(dir, sec.fileName)
			if err := os.WriteFile(dest, encoded, 0o644); err != nil {
				return fmt.Errorf("write %s: %w", dest, err)
			}
			filesWritten = append(filesWritten, dest)
		}
		return writeJSONOutput(out, map[string]any{
			"action":  "state.export",
			"out_dir": dir,
			"counts":  counts,
			"files":   filesWritten,
		})
	}

	var allDocs []any
	counts := map[string]int{}
	for _, sec := range sections {
		counts[sec.key] = len(sec.docs)
		allDocs = append(allDocs, sec.docs...)
	}
	encoded, err := encodeYAMLDocs(allDocs)
	if err != nil {
		return err
	}
	if dest := strings.TrimSpace(*outFile); dest != "" {
		if err := os.WriteFile(dest, encoded, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dest, err)
		}
		return writeJSONOutput(out, map[string]any{
			"action": "state.export",
			"out":    dest,
			"counts": counts,
			"total":  len(allDocs),
		})
	}
	_, err = out.Write(encoded)
	return err
}
