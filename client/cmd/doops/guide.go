package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// guideScenario is one task an operator asks for, written as the commands to run
// in order. `doops guide` prints these from the installed binary, so the chain
// always matches the commands this binary accepts.
type guideScenario struct {
	summary string
	steps   []string
	notes   []string
}

var guideScenarios = map[string]guideScenario{
	"onboard": {
		summary: "connect this machine to a Gateway target",
		steps: []string{
			"doops login --gateway <gateway-url> --username <user>  # enter the password at the hidden terminal prompt",
			"doops list                                              # choose an actual configured route name for <t>",
			"doops targets --target <t>",
			"doops exec --target <t> --cmd hostname            # online heartbeat is not enough; this proves the command channel",
		},
		notes: []string{
			`For automation, substitute the following for the login step: printf '%s' "$DOOPS_GATEWAY_TOKEN" | doops login --gateway <gateway-url> --token-stdin`,
			"Login is shared by routes on this Gateway. Login by URL adds visible online routes without renaming existing ones.",
			"To discover routes later with the saved login, use doops sync --target <t>. If no route exists yet, use doops login --gateway <gateway-url> again.",
		},
	},
	"diagnose": {
		summary: "find out what is wrong on a target",
		steps: []string{
			"doops targets --target <t>",
			"doops k8s --target <t> get pods -n <ns>",
			"doops k8s --target <t> events -n <ns>",
			"doops k8s --target <t> logs <pod> -n <ns> --previous --since 10m",
			"doops k8s --target <t> helm history <release> -n <ns>",
			"doops ask --target <t> --msg '<what to investigate>'   # let the edge agent reason over the cluster",
		},
	},
	"release": {
		summary: "install or upgrade a Helm release",
		steps: []string{
			"doops k8s --target <t> helm history <release> -n <ns>   # current revision = rollback target",
			"doops ask --target <t> --apply --msg 'release <release> in <ns>, chart <url or session path>'",
			"doops k8s --target <t> helm history <release> -n <ns>   # new revision is deployed",
		},
		notes: []string{
			"to apply a reviewed JSON plan instead of --msg, use doops -session <id> ask --target <t> --apply --application-plan plan.json [--credential <name>]",
			"the Agent runs native Helm with --wait and verifies this call's deployed revision; Charts need no workload, Ingress or image",
			"Chart download credentials are selected by HTTPS origin; --credential <name> selects among bindings for the same origin",
			"exec runs helm/kubectl as given when you need a lower-level command",
		},
	},
	"credential": {
		summary: "store a secret once and bind it to a target",
		steps: []string{
			"printf '%s' '{\"data\":{\"token\":\"...\"}}' | doops credential configure --target <t> --name <n> --type <type> --scope personal --namespace <ns>",
			"doops credential configure --target <t> --name <n> --type opaque --scope personal --namespace <ns> --from-secret <secret> --keys <k1,k2>   # import an existing Secret",
			"doops credential list --target <t>",
		},
		notes: []string{"payloads go through stdin only; runtime use is --credential <name>"},
	},
	"upgrade": {
		summary: "inspect fleet versions, manage releases/policies, and run automated Agent upgrades",
		steps: []string{
			"doops upgrade status --target <admin-t>                                              # view Gateway, catalog, and fleet version matrix",
			"doops upgrade release add --target <admin-t> --version <v> --commit <sha> --image <repo>@sha256:<digest>",
			"doops upgrade policy set --target <admin-t> --cluster <c> --delegate <inst> [--mirror-repo <repo> --sync-mirror]",
			"doops upgrade rollout create --target <admin-t> --release <v> --targets <c/i,...> --wait",
			"doops upgrade --target <t> --image <repo>@sha256:<digest>                            # single-target direct self-upgrade",
		},
		notes: []string{"server-side rollouts support canary-first waves, active-op draining, Harbor mirror pre-sync, candidate-image delegate Jobs, reconnect verification, and automatic rollback; later: doops upgrade rollout rollback --target <admin-t> --id <rollout-id>"},
	},
	"user": {
		summary: "give someone access to one target",
		steps: []string{
			"doops admin user create --target <admin-t> --user <u> --generate-password --grant-target <t>",
			"doops admin grant list --target <admin-t> --user-id <id>",
		},
	},
	"files": {
		summary: "move code or files to and from a target",
		steps: []string{
			"doops push --target <t> --src <dir>                # lands in /root/ws/<session> (default --storage cos; add --storage gateway without COS)",
			"doops exec --target <t> --cmd 'cd /root/ws/<session> && <cmd>'",
			"doops pull --target <t> --dest <new-dir> -session <session>   # add --storage gateway to pull live remote workspace without COS",
		},
		notes: []string{
			"push, pull, read, and write all default to --storage cos (requires Gateway COS configuration); pass --storage gateway in environments without COS",
			"with --storage gateway, read/write operate on relative paths inside /root/ws/<session> (not arbitrary host paths); pull refuses existing non-empty/.git directories unless --force is passed",
		},
	},
	"assets": {
		summary: "inspect and maintain DoOps control-plane assets, website probes, and monitoring",
		steps: []string{
			"doops asset system list --target <t> --url <url>                              # locate owning business system, bound target, and revision",
			"doops asset system website-remove --target <t> --id <asset-id> --url <url> --dry-run   # preview impact without mutating",
			"doops asset system website-remove --target <t> --id <asset-id> --url <url> --revision <n>   # remove site with optimistic lock + read-after-write verify",
			"doops monitor runs trigger --target <t> --skill inspect-app-web --bound-target <cluster>/<instance> --wait   # re-verify probe clears the alert",
		},
		notes: []string{
			"website probe targets live under business systems (/v1/assets/systems), not catalog kind=website",
			"if a system holds multiple sites or deployments, use website-remove so only the unwanted site is removed",
			"for DB/image/repository/plugin catalog entries use doops asset catalog list|create|update|delete; for machines use doops machines get|update|delete",
		},
	},
}

func runGuide(args []string, w io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		names := make([]string, 0, len(guideScenarios))
		for name := range guideScenarios {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintln(w, "doops guide <scenario> prints the commands for a task, in order.")
		fmt.Fprintln(w, "-session is auto-generated when omitted for most commands (explicit -session is required for pull, clean without --workspace, and credential preflight).")
		fmt.Fprintln(w)
		for _, name := range names {
			fmt.Fprintf(w, "  %-11s %s\n", name, guideScenarios[name].summary)
		}
		return nil
	}
	name := strings.TrimSpace(args[0])
	scenario, ok := guideScenarios[name]
	if !ok {
		names := make([]string, 0, len(guideScenarios))
		for known := range guideScenarios {
			names = append(names, known)
		}
		if closest := closestWord(name, names); closest != "" {
			return fmt.Errorf("%s", withNext(fmt.Sprintf("no guide %q; did you mean %q?", name, closest), "doops guide "+closest))
		}
		return fmt.Errorf("%s", withNext(fmt.Sprintf("no guide %q", name), "doops guide"))
	}
	fmt.Fprintf(w, "%s: %s\n\n", name, scenario.summary)
	for index, step := range scenario.steps {
		fmt.Fprintf(w, "%d. %s\n", index+1, step)
	}
	for _, note := range scenario.notes {
		fmt.Fprintf(w, "\n- %s", note)
	}
	if len(scenario.notes) != 0 {
		fmt.Fprintln(w)
	}
	return nil
}
