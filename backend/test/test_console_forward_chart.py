import subprocess
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1] / "deploy/helm/doops-control-plane"
KEY = "DOOPS_CONSOLE_FORWARD_SECRET"


def render(*values, check=True):
    args = ["helm", "template", "qa", str(CHART), "--set", "image.tag=qa"]
    for value in values:
        args.extend(["--set", value])
    return subprocess.run(args, text=True, capture_output=True, check=check)


def test_console_forward_config_matches_gateway_and_web():
    for values, name, hops in [
        ([], "qa-console-forward", "1"),
        (["ingress.enabled=false"], "qa-console-forward", "0"),
        (["consoleForward.existingSecret=qa-external", "consoleForward.trustedProxyHops=2"], "qa-external", "2"),
    ]:
        manifest = render(*values).stdout
        docs = [doc for doc in yaml.safe_load_all(manifest) if doc]
        secrets = [doc for doc in docs if doc["kind"] == "Secret" and KEY in doc.get("stringData", {})]
        if name == "qa-external":
            assert not secrets
            assert render(*values).stdout == manifest
        else:
            assert len(secrets) == 1 and secrets[0]["metadata"]["name"] == name
            assert len(secrets[0]["stringData"][KEY]) == 48
        containers = [doc["spec"]["template"]["spec"]["containers"][0] for doc in docs if doc["kind"] == "Deployment"]
        assert {c["name"] for c in containers} == {"web", "gateway"}
        for c in containers:
            ref, = [item for item in c["env"] if item["name"] == KEY]
            assert ref["valueFrom"]["secretKeyRef"] == {"name": name, "key": KEY}
            if c["name"] == "web":
                assert [e["value"] for e in c["env"] if e["name"] == "DOOPS_CONSOLE_TRUSTED_PROXY_HOPS"] == [hops]


def test_console_forward_rejects_invalid_proxy_hops():
    for invalid in ("-1", "17", "auto"):
        result = render("consoleForward.trustedProxyHops=" + invalid, check=False)
        assert result.returncode != 0 and "consoleForward.trustedProxyHops" in result.stderr
