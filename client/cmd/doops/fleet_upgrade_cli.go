package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

type cliFleetRelease struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	Commit     string `json:"commit"`
	AgentImage string `json:"agent_image"`
	CIURL      string `json:"ci_url,omitempty"`
	Channel    string `json:"channel"`
	Notes      string `json:"notes,omitempty"`
	CreatedAt  string `json:"created_at"`
	CreatedBy  string `json:"created_by,omitempty"`
}

type cliFleetTargetOverride struct {
	Namespace             string `json:"namespace,omitempty"`
	Workload              string `json:"workload,omitempty"`
	ImageMirrorRepository string `json:"image_mirror_repository,omitempty"`
	Strategy              string `json:"strategy,omitempty"`
	SyncMirror            *bool  `json:"sync_mirror,omitempty"`
}

type cliFleetClusterPolicy struct {
	Cluster               string                            `json:"cluster"`
	DelegateInstance      string                            `json:"delegate_instance,omitempty"`
	ImageMirrorRepository string                            `json:"image_mirror_repository,omitempty"`
	SyncMirror            bool                              `json:"sync_mirror"`
	TargetOverrides       map[string]cliFleetTargetOverride `json:"target_overrides,omitempty"`
	UpdatedAt             string                            `json:"updated_at,omitempty"`
}

type cliFleetRolloutTarget struct {
	Cluster          string `json:"cluster"`
	Instance         string `json:"instance"`
	Key              string `json:"key"`
	Wave             int    `json:"wave"`
	Strategy         string `json:"strategy"`
	DelegateInstance string `json:"delegate_instance,omitempty"`
	EffectiveImage   string `json:"effective_image,omitempty"`
	Phase            string `json:"phase"`
	VerifiedVersion  string `json:"verified_version,omitempty"`
	VerifiedCommit   string `json:"verified_commit,omitempty"`
	Category         string `json:"category,omitempty"`
	Error            string `json:"error,omitempty"`
	RollbackOutcome  string `json:"rollback_outcome,omitempty"`
}

type cliFleetRollout struct {
	ID            string                  `json:"id"`
	ReleaseID     string                  `json:"release_id,omitempty"`
	TargetVersion string                  `json:"target_version,omitempty"`
	TargetCommit  string                  `json:"target_commit,omitempty"`
	Mode          string                  `json:"mode"`
	Strategy      string                  `json:"strategy"`
	Status        string                  `json:"status"`
	PauseReason   string                  `json:"pause_reason,omitempty"`
	CurrentWave   int                     `json:"current_wave"`
	TotalWaves    int                     `json:"total_waves"`
	CreatedAt     string                  `json:"created_at"`
	UpdatedAt     string                  `json:"updated_at"`
	Targets       []cliFleetRolloutTarget `json:"targets"`
}

type cliFleetAgentMatrixItem struct {
	Cluster             string `json:"cluster"`
	Instance            string `json:"instance"`
	Key                 string `json:"key"`
	Status              string `json:"status"`
	Mode                string `json:"mode,omitempty"`
	PodNamespace        string `json:"pod_namespace,omitempty"`
	ReleaseVersion      string `json:"release_version,omitempty"`
	ReleaseCommit       string `json:"release_commit,omitempty"`
	VersionState        string `json:"version_state"`
	EffectiveStrategy   string `json:"effective_strategy"`
	DelegateInstance    string `json:"delegate_instance,omitempty"`
	EffectiveMirrorRepo string `json:"effective_mirror_repo,omitempty"`
}

type cliFleetOverview struct {
	GatewayVersion string                    `json:"gateway_version"`
	GatewayCommit  string                    `json:"gateway_commit"`
	LatestRelease  *cliFleetRelease          `json:"latest_release,omitempty"`
	Releases       []cliFleetRelease         `json:"releases"`
	Policies       []cliFleetClusterPolicy   `json:"policies"`
	Agents         []cliFleetAgentMatrixItem `json:"agents"`
	Rollouts       []cliFleetRollout         `json:"rollouts"`
	Summary        struct {
		Total          int `json:"total"`
		Online         int `json:"online"`
		Offline        int `json:"offline"`
		Aligned        int `json:"aligned"`
		Drifted        int `json:"drifted"`
		Unknown        int `json:"unknown"`
		ActiveRollouts int `json:"active_rollouts"`
	} `json:"summary"`
}

func isFleetUpgradeSubcommand(arg string) bool {
	switch strings.TrimSpace(arg) {
	case "status", "release", "policy", "rollout", "discover":
		return true
	default:
		return false
	}
}

func runFleetUpgradeCommand(sub string, args []string, servers []Server, configErr error) {
	switch sub {
	case "status":
		runFleetUpgradeStatus(args, servers, configErr)
	case "release":
		runFleetUpgradeRelease(args, servers, configErr)
	case "policy":
		runFleetUpgradePolicy(args, servers, configErr)
	case "rollout":
		runFleetUpgradeRollout(args, servers, configErr)
	case "discover":
		runFleetUpgradeDiscover(args, servers, configErr)
	default:
		fmt.Fprintf(os.Stderr, "Unknown upgrade subcommand %q (expected status|release|policy|rollout|discover)\n", sub)
		os.Exit(2)
	}
}

func runFleetUpgradeStatus(args []string, servers []Server, configErr error) {
	fs := flag.NewFlagSet("upgrade status", flag.ContinueOnError)
	target := fs.String("target", "", "Configured admin Gateway target")
	asJSON := fs.Bool("json", false, "Print raw JSON response")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	gw, tok := applyTarget(*target, servers, configErr)
	raw, err := gatewayAdminRequest("GET", gw, tok, "/v1/admin/upgrades/overview", nil, nil)
	exitOnErr(err)
	if *asJSON {
		fmt.Println(string(raw))
		return
	}
	var ov cliFleetOverview
	exitOnErr(json.Unmarshal(raw, &ov))
	fmt.Printf("Gateway:  version=%s commit=%s\n", nonEmptyDash(ov.GatewayVersion), shortSHA(ov.GatewayCommit))
	if ov.LatestRelease != nil {
		fmt.Printf("Catalog:  latest=%s (%s) image=%s\n", ov.LatestRelease.Version, shortSHA(ov.LatestRelease.Commit), ov.LatestRelease.AgentImage)
	}
	fmt.Printf("Fleet:    total=%d online=%d aligned=%d drifted=%d unknown=%d offline=%d active_rollouts=%d\n\n",
		ov.Summary.Total, ov.Summary.Online, ov.Summary.Aligned, ov.Summary.Drifted, ov.Summary.Unknown, ov.Summary.Offline, ov.Summary.ActiveRollouts)

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TARGET\tSTATUS\tVERSION\tCOMMIT\tSTATE\tSTRATEGY\tDELEGATE\tMIRROR")
	for _, a := range ov.Agents {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			a.Key, a.Status, nonEmptyDash(a.ReleaseVersion), shortSHA(a.ReleaseCommit),
			a.VersionState, a.EffectiveStrategy, nonEmptyDash(a.DelegateInstance), nonEmptyDash(a.EffectiveMirrorRepo))
	}
	_ = tw.Flush()
}

func runFleetUpgradeRelease(args []string, servers []Server, configErr error) {
	const usage = "Usage: doops upgrade release <list|add|delete> [flags]\n"
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if isHelpArg(args[0]) {
		fmt.Fprint(os.Stdout, usage)
		return
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		fs := flag.NewFlagSet("upgrade release list", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		raw, err := gatewayAdminRequest("GET", gw, tok, "/v1/admin/upgrades/releases", nil, nil)
		exitOnErr(err)
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		var parsed struct {
			Releases []cliFleetRelease `json:"releases"`
		}
		exitOnErr(json.Unmarshal(raw, &parsed))
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tVERSION\tCHANNEL\tCOMMIT\tAGENT_IMAGE\tCREATED_AT")
		for _, r := range parsed.Releases {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Version, r.Channel, shortSHA(r.Commit), r.AgentImage, r.CreatedAt)
		}
		_ = tw.Flush()

	case "add":
		fs := flag.NewFlagSet("upgrade release add", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		version := fs.String("version", "", "Release version (e.g. v0.3.219)")
		commit := fs.String("commit", "", "Full 40-char git commit SHA")
		image := fs.String("image", "", "Immutable Agent image (repository@sha256:...)")
		ciURL := fs.String("ci-url", "", "Optional HTTPS CI build URL")
		channel := fs.String("channel", "stable", "Release channel: stable or canary")
		notes := fs.String("notes", "", "Optional release summary notes")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		body, _ := json.Marshal(map[string]any{
			"version":     strings.TrimSpace(*version),
			"commit":      strings.TrimSpace(*commit),
			"agent_image": strings.TrimSpace(*image),
			"ci_url":      strings.TrimSpace(*ciURL),
			"channel":     strings.TrimSpace(*channel),
			"notes":       strings.TrimSpace(*notes),
		})
		raw, err := gatewayAdminRequest("POST", gw, tok, "/v1/admin/upgrades/releases", nil, body)
		exitOnErr(err)
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		var parsed struct {
			Release cliFleetRelease `json:"release"`
		}
		exitOnErr(json.Unmarshal(raw, &parsed))
		fmt.Printf("Registered release %s (id=%s commit=%s image=%s)\n", parsed.Release.Version, parsed.Release.ID, shortSHA(parsed.Release.Commit), parsed.Release.AgentImage)

	case "delete":
		fs := flag.NewFlagSet("upgrade release delete", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		id := fs.String("id", "", "Release ID or version")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		q := url.Values{"id": []string{strings.TrimSpace(*id)}}
		_, err := gatewayAdminRequest("DELETE", gw, tok, "/v1/admin/upgrades/releases", q, nil)
		exitOnErr(err)
		fmt.Printf("Deleted release %s\n", strings.TrimSpace(*id))

	default:
		fmt.Fprintf(os.Stderr, "Unknown release action %q (expected list|add|delete)\n", sub)
		os.Exit(2)
	}
}

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func runFleetUpgradePolicy(args []string, servers []Server, configErr error) {
	const usage = "Usage: doops upgrade policy <list|set|delete> [flags]\n"
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if isHelpArg(args[0]) {
		fmt.Fprint(os.Stdout, usage)
		return
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		fs := flag.NewFlagSet("upgrade policy list", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		raw, err := gatewayAdminRequest("GET", gw, tok, "/v1/admin/upgrades/policies", nil, nil)
		exitOnErr(err)
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		var parsed struct {
			Policies []cliFleetClusterPolicy `json:"policies"`
		}
		exitOnErr(json.Unmarshal(raw, &parsed))
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CLUSTER\tDELEGATE\tMIRROR_REPO\tSYNC_MIRROR\tOVERRIDES")
		for _, p := range parsed.Policies {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%d\n", p.Cluster, nonEmptyDash(p.DelegateInstance), nonEmptyDash(p.ImageMirrorRepository), p.SyncMirror, len(p.TargetOverrides))
		}
		_ = tw.Flush()

	case "set":
		fs := flag.NewFlagSet("upgrade policy set", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		cluster := fs.String("cluster", "", "Cluster name")
		delegate := fs.String("delegate", "", "Same-cluster delegate instance (e.g. admin)")
		mirrorRepo := fs.String("mirror-repo", "", "Default cluster mirror repository (e.g. registry.internal.example/doops/doops-agent)")
		syncMirror := fs.Bool("sync-mirror", false, "Run skopeo mirror pre-sync before rolling out")
		var overrides multiStringFlag
		fs.Var(&overrides, "override", "Per-instance override: instance=namespace:workload:mirror_repo:strategy (repeatable)")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		overrideMap, err := parseCLITargetOverrides(overrides)
		exitOnErr(err)
		body, _ := json.Marshal(cliFleetClusterPolicy{
			Cluster:               strings.TrimSpace(*cluster),
			DelegateInstance:      strings.TrimSpace(*delegate),
			ImageMirrorRepository: strings.TrimSpace(*mirrorRepo),
			SyncMirror:            *syncMirror,
			TargetOverrides:       overrideMap,
		})
		raw, err := gatewayAdminRequest("PUT", gw, tok, "/v1/admin/upgrades/policies", nil, body)
		exitOnErr(err)
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		fmt.Printf("Saved cluster upgrade policy for %s (delegate=%s mirror=%s sync=%v overrides=%d)\n",
			strings.TrimSpace(*cluster), nonEmptyDash(*delegate), nonEmptyDash(*mirrorRepo), *syncMirror, len(overrideMap))

	case "delete":
		fs := flag.NewFlagSet("upgrade policy delete", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		cluster := fs.String("cluster", "", "Cluster name")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		q := url.Values{"cluster": []string{strings.TrimSpace(*cluster)}}
		_, err := gatewayAdminRequest("DELETE", gw, tok, "/v1/admin/upgrades/policies", q, nil)
		exitOnErr(err)
		fmt.Printf("Deleted cluster upgrade policy for %s\n", strings.TrimSpace(*cluster))

	default:
		fmt.Fprintf(os.Stderr, "Unknown policy action %q (expected list|set|delete)\n", sub)
		os.Exit(2)
	}
}

func parseCLITargetOverrides(entries []string) (map[string]cliFleetTargetOverride, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make(map[string]cliFleetTargetOverride, len(entries))
	for _, raw := range entries {
		inst, spec, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok || strings.TrimSpace(inst) == "" {
			return nil, fmt.Errorf("invalid --override %q (expected instance=namespace:workload:mirror_repo:strategy)", raw)
		}
		parts := strings.Split(spec, ":")
		var ov cliFleetTargetOverride
		if len(parts) > 0 {
			ov.Namespace = strings.TrimSpace(parts[0])
		}
		if len(parts) > 1 {
			ov.Workload = strings.TrimSpace(parts[1])
		}
		if len(parts) > 2 {
			// Handle optional host:port/repo if user passed port inside mirror repo by joining middle parts when strategy is last.
			if len(parts) == 3 {
				ov.ImageMirrorRepository = strings.TrimSpace(parts[2])
			} else {
				last := strings.TrimSpace(parts[len(parts)-1])
				if last == "" || last == "auto" || last == "self" || last == "delegate" {
					ov.Strategy = last
					ov.ImageMirrorRepository = strings.TrimSpace(strings.Join(parts[2:len(parts)-1], ":"))
				} else {
					ov.ImageMirrorRepository = strings.TrimSpace(strings.Join(parts[2:], ":"))
				}
			}
		}
		out[strings.TrimSpace(inst)] = ov
	}
	return out, nil
}

func runFleetUpgradeRollout(args []string, servers []Server, configErr error) {
	const usage = "Usage: doops upgrade rollout <create|status|resume|cancel|rollback> [flags]\n"
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if isHelpArg(args[0]) {
		fmt.Fprint(os.Stdout, usage)
		return
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "create":
		fs := flag.NewFlagSet("upgrade rollout create", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		releaseID := fs.String("release", "", "Release ID or version from catalog")
		image := fs.String("image", "", "Explicit image (when --release is omitted)")
		commit := fs.String("commit", "", "Explicit 40-char commit (when --release is omitted)")
		targetsArg := fs.String("targets", "", "Comma-separated cluster/instance targets (e.g. prod-cluster/worker-a,prod-cluster/worker-b)")
		mode := fs.String("mode", "apply", "Rollout mode: apply, preflight, or rollback")
		strategy := fs.String("strategy", "auto", "Strategy: auto, self, or delegate")
		canaryFirst := fs.Bool("canary-first", true, "Upgrade first target alone as canary before remaining waves")
		batchSize := fs.Int("batch-size", 2, "Concurrency per wave after canary")
		pauseOnFailure := fs.Bool("pause-on-failure", true, "Auto-pause remaining waves when a target fails")
		waitForDrain := fs.Bool("wait-for-drain", true, "Wait for active operations to drain before upgrading")
		allowMissingBaseline := fs.Bool("allow-missing-rollback-baseline", false, "Allow self-upgrade without pullable rollback baseline")
		waitDone := fs.Bool("wait", false, "Wait until rollout finishes or pauses")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		refs, err := parseCLIRolloutTargets(*targetsArg)
		exitOnErr(err)
		payload := map[string]any{
			"release_id":                      strings.TrimSpace(*releaseID),
			"image":                           strings.TrimSpace(*image),
			"target_commit":                   strings.TrimSpace(*commit),
			"targets":                         refs,
			"mode":                            strings.TrimSpace(*mode),
			"strategy":                        strings.TrimSpace(*strategy),
			"canary_first":                    *canaryFirst,
			"batch_size":                      *batchSize,
			"pause_on_failure":                *pauseOnFailure,
			"wait_for_drain":                  *waitForDrain,
			"allow_missing_rollback_baseline": *allowMissingBaseline,
		}
		body, _ := json.Marshal(payload)
		raw, err := gatewayAdminRequest("POST", gw, tok, "/v1/admin/upgrades/rollouts", nil, body)
		exitOnErr(err)
		var parsed struct {
			Rollout cliFleetRollout `json:"rollout"`
		}
		exitOnErr(json.Unmarshal(raw, &parsed))
		if *waitDone {
			finalRollout, err := waitCLIFleetRollout(gw, tok, parsed.Rollout.ID)
			exitOnErr(err)
			if *asJSON {
				enc, _ := json.MarshalIndent(finalRollout, "", "  ")
				fmt.Println(string(enc))
			} else {
				printCLIFleetRollout(finalRollout)
			}
			if finalRollout.Status == "failed" || finalRollout.Status == "cancelled" {
				os.Exit(1)
			}
			return
		}
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		printCLIFleetRollout(parsed.Rollout)

	case "status":
		fs := flag.NewFlagSet("upgrade rollout status", flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		id := fs.String("id", "", "Rollout ID (lists recent rollouts if omitted)")
		watch := fs.Bool("watch", false, "Poll until rollout reaches terminal/paused state")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		if strings.TrimSpace(*id) == "" {
			raw, err := gatewayAdminRequest("GET", gw, tok, "/v1/admin/upgrades/rollouts", nil, nil)
			exitOnErr(err)
			if *asJSON {
				fmt.Println(string(raw))
				return
			}
			var parsed struct {
				Rollouts []cliFleetRollout `json:"rollouts"`
			}
			exitOnErr(json.Unmarshal(raw, &parsed))
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tMODE\tVERSION\tSTATUS\tWAVES\tTARGETS\tCREATED_AT")
			for _, r := range parsed.Rollouts {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d/%d\t%d\t%s\n", r.ID, r.Mode, nonEmptyDash(r.TargetVersion), r.Status, r.CurrentWave, r.TotalWaves, len(r.Targets), r.CreatedAt)
			}
			_ = tw.Flush()
			return
		}
		if *watch {
			finalRollout, err := waitCLIFleetRollout(gw, tok, strings.TrimSpace(*id))
			exitOnErr(err)
			if *asJSON {
				enc, _ := json.MarshalIndent(finalRollout, "", "  ")
				fmt.Println(string(enc))
			} else {
				printCLIFleetRollout(finalRollout)
			}
			return
		}
		raw, err := gatewayAdminRequest("GET", gw, tok, "/v1/admin/upgrades/rollouts/"+url.PathEscape(strings.TrimSpace(*id)), nil, nil)
		exitOnErr(err)
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		var parsed struct {
			Rollout cliFleetRollout `json:"rollout"`
		}
		exitOnErr(json.Unmarshal(raw, &parsed))
		printCLIFleetRollout(parsed.Rollout)

	case "resume", "cancel", "rollback":
		fs := flag.NewFlagSet("upgrade rollout "+sub, flag.ContinueOnError)
		target := fs.String("target", "", "Configured admin Gateway target")
		id := fs.String("id", "", "Rollout ID")
		targetsArg := fs.String("targets", "", "Optional comma-separated cluster/instance targets (rollback only)")
		asJSON := fs.Bool("json", false, "Print raw JSON")
		if helpShown, err := parseFlagSetWithHelp(fs, rest, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		gw, tok := applyTarget(*target, servers, configErr)
		var body []byte
		if sub == "rollback" && strings.TrimSpace(*targetsArg) != "" {
			refs, err := parseCLIRolloutTargets(*targetsArg)
			exitOnErr(err)
			body, _ = json.Marshal(map[string]any{"targets": refs})
		}
		raw, err := gatewayAdminRequest("POST", gw, tok, "/v1/admin/upgrades/rollouts/"+url.PathEscape(strings.TrimSpace(*id))+"/"+sub, nil, body)
		exitOnErr(err)
		if *asJSON {
			fmt.Println(string(raw))
			return
		}
		var parsed struct {
			Rollout cliFleetRollout `json:"rollout"`
		}
		exitOnErr(json.Unmarshal(raw, &parsed))
		printCLIFleetRollout(parsed.Rollout)

	default:
		fmt.Fprintf(os.Stderr, "Unknown rollout action %q (expected create|status|resume|cancel|rollback)\n", sub)
		os.Exit(2)
	}
}

func runFleetUpgradeDiscover(args []string, servers []Server, configErr error) {
	fs := flag.NewFlagSet("upgrade discover", flag.ContinueOnError)
	target := fs.String("target", "", "Configured admin Gateway target")
	cluster := fs.String("cluster", "", "Target cluster")
	instance := fs.String("instance", "", "Target instance")
	delegate := fs.String("delegate", "", "Optional delegate instance override")
	namespace := fs.String("namespace", "", "Optional target namespace")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	gw, tok := applyTarget(*target, servers, configErr)
	body, _ := json.Marshal(map[string]string{
		"cluster":           strings.TrimSpace(*cluster),
		"instance":          strings.TrimSpace(*instance),
		"delegate_instance": strings.TrimSpace(*delegate),
		"namespace":         strings.TrimSpace(*namespace),
	})
	raw, err := gatewayAdminRequest("POST", gw, tok, "/v1/admin/upgrades/discover", nil, body)
	exitOnErr(err)
	fmt.Println(string(raw))
}

func parseCLIRolloutTargets(raw string) ([]map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("--targets is required (comma-separated cluster/instance)")
	}
	parts := strings.Split(raw, ",")
	out := make([]map[string]string, 0, len(parts))
	for _, part := range parts {
		c, i, ok := strings.Cut(strings.TrimSpace(part), "/")
		if !ok || strings.TrimSpace(c) == "" || strings.TrimSpace(i) == "" {
			return nil, fmt.Errorf("invalid target %q (expected cluster/instance)", part)
		}
		out = append(out, map[string]string{"cluster": strings.TrimSpace(c), "instance": strings.TrimSpace(i)})
	}
	return out, nil
}

func waitCLIFleetRollout(gw, tok, id string) (cliFleetRollout, error) {
	for {
		raw, err := gatewayAdminRequest("GET", gw, tok, "/v1/admin/upgrades/rollouts/"+url.PathEscape(id), nil, nil)
		if err != nil {
			return cliFleetRollout{}, err
		}
		var parsed struct {
			Rollout cliFleetRollout `json:"rollout"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return cliFleetRollout{}, err
		}
		if parsed.Rollout.Status != "running" && parsed.Rollout.Status != "pending" {
			return parsed.Rollout, nil
		}
		time.Sleep(3 * time.Second)
	}
}

func printCLIFleetRollout(r cliFleetRollout) {
	fmt.Printf("Rollout: %s  mode=%s  status=%s  version=%s (%s)  wave=%d/%d\n",
		r.ID, r.Mode, r.Status, nonEmptyDash(r.TargetVersion), shortSHA(r.TargetCommit), r.CurrentWave, r.TotalWaves)
	if r.PauseReason != "" {
		fmt.Printf("Paused:  %s\n", r.PauseReason)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "WAVE\tTARGET\tSTRATEGY\tPHASE\tVERIFIED\tROLLBACK\tDETAIL")
	for _, t := range r.Targets {
		verified := nonEmptyDash(t.VerifiedVersion)
		if t.VerifiedCommit != "" {
			verified = fmt.Sprintf("%s (%s)", nonEmptyDash(t.VerifiedVersion), shortSHA(t.VerifiedCommit))
		}
		detail := t.Error
		if detail == "" {
			detail = t.EffectiveImage
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
			t.Wave, t.Key, t.Strategy, t.Phase, verified, nonEmptyDash(t.RollbackOutcome), nonEmptyDash(detail))
	}
	_ = tw.Flush()
}

func nonEmptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func shortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 8 {
		return s[:8]
	}
	return nonEmptyDash(s)
}
