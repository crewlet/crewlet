"""Says which provider Hermes Agent takes each name of the JSON list in argv[1] for: one line,
"crewlet-providers " and a JSON object of the names it knows, each to the provider's id,
the empty name to the one it picks for a run where nothing names one, and "-m MODEL" to the
one that model names itself, if it does, with the home's settings, a space and the model
asked of it. With
"addresses" for argv[2], each to the address its calls go to where nothing sets one. Run
under Hermes's own interpreter, whose table of names and plugins is the only one that is right
for the release installed."""
import json
import os
import subprocess
import sys
import tempfile

what = sys.argv[2:]
if what == ["addresses"]:
    # Asked again where nothing sets one: an empty home and no variable. Not of the launcher,
    # which would first install Hermes's packages into such a home.
    with tempfile.TemporaryDirectory() as home:
        env = {"HOME": home, "HERMES_HOME": home, "PYTHONPATH": os.pathsep.join(sys.path)}
        asked = [sys.executable, "-P", os.path.abspath(sys.argv[0]), sys.argv[1], "addresses", "here"]
        sys.exit(subprocess.run(asked, cwd=home, env=env).returncode)

from hermes_cli.auth import PROVIDER_REGISTRY, _plugin_aliases, is_runtime_provider_routable
from providers import get_provider_profile


def address(name):
    row, profile = PROVIDER_REGISTRY.get(name), get_provider_profile(name)
    stated = (row and row.inference_base_url) or (profile and profile.base_url)
    if not stated and name == "gemini":  # Which from 1.0.8 on says it here alone.
        try:
            from agent.gemini_urls import DEFAULT_GEMINI_BASE_URL as stated
        except ImportError:
            pass
    return stated or ""


names = json.loads(sys.argv[1])
if not what and any(not name or name.startswith("-m ") for name in names):
    # Whom a call goes to, as its own Hermes has it: the home's .env goes over the environment.
    from hermes_cli.env_loader import load_hermes_dotenv
    load_hermes_dotenv(load_external_secrets=False)
if what:
    known = {name: address(name) for name in names}
else:
    aliases = _plugin_aliases()
    known = {name: str(aliases.get(name, name)).strip().lower() for name in names if name and is_runtime_provider_routable(name)}
    for name in names:
        if name.startswith("-m "):
            from hermes_cli.config import load_config
            from hermes_cli.model_switch import resolve_startup_model_route
            box = load_config()
            section = box.get("model")
            named = (section.get("provider") if isinstance(section, dict) else None) or box.get("provider") \
                or os.environ.get("HERMES_INFERENCE_PROVIDER") or ""
            chosen = resolve_startup_model_route(name[3:], current_provider=str(named).strip().lower(), alias_config=box,
                                                 user_providers=box.get("providers"), custom_providers=box.get("custom_providers"))
            if chosen is not None and chosen.provider:
                known[name] = "%s %s" % (str(aliases.get(chosen.provider.strip().lower(), chosen.provider)).strip().lower(), chosen.model)
    if "" in names:
        from hermes_cli.runtime_provider import resolve_runtime_provider
        known[""] = str(resolve_runtime_provider()["provider"])
print("crewlet-providers " + json.dumps(known))
