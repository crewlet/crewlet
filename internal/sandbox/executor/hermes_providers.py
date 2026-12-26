"""Says which provider Hermes Agent takes each name of the JSON list in argv[1] for: one line,
"crewlet-providers " and a JSON object of the names it knows, each to the provider's id. With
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
    return (row and row.inference_base_url) or (profile and profile.base_url) or ""


names = json.loads(sys.argv[1])
if what:
    known = {name: address(name) for name in names}
else:
    aliases = _plugin_aliases()
    known = {name: str(aliases.get(name, name)).strip().lower() for name in names if is_runtime_provider_routable(name)}
print("crewlet-providers " + json.dumps(known))
