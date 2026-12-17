package executor

// hermesCronStandIn is what the carry script's cronoff reads of Hermes
// 0.23.3's own modules, as those read it (read off 0.23.3's source): the
// CronScheduler contract, `name` and `start` abstract and is_available true
// unless a provider says otherwise; resolve_cron_scheduler, the built-in
// ticker for an empty or built-in cron.provider and for one not found, not
// available or failing to load; the user provider found under HERMES_HOME's
// plugins by an __init__.py naming CronScheduler in its first 8 KiB, its
// subclass instantiated; the gateway's tick set, the default home and each
// named profile under it, and the built-in ticker whatever cron.provider
// names once there are two. The built-in's cron.scheduler, which fires jobs,
// raises if imported.
var hermesCronStandIn = map[string]string{
	"cron/__init__.py":  "",
	"cron/scheduler.py": "raise RuntimeError('the jobs were read')\n",
	"cron/scheduler_provider.py": `from abc import ABC, abstractmethod
class CronScheduler(ABC):
    @property
    @abstractmethod
    def name(self): ...
    def is_available(self):
        return True
    @abstractmethod
    def start(self, stop_event, *, adapters=None, loop=None, interval=60): ...
class InProcessCronScheduler(CronScheduler):
    @property
    def name(self):
        return "builtin"
    def start(self, stop_event, *, adapters=None, loop=None, interval=60, **_):
        import cron.scheduler
def resolve_cron_scheduler():
    name = ""
    try:
        from hermes_cli.config import cfg_get, load_config
        name = (cfg_get(load_config(), "cron", "provider", default="") or "").strip()
    except Exception:
        pass
    if not name or name in ("builtin", "in-process", "inprocess"):
        return InProcessCronScheduler()
    try:
        from plugins.cron_providers import load_cron_scheduler
        provider = load_cron_scheduler(name)
        if provider is None or not provider.is_available():
            return InProcessCronScheduler()
        return provider
    except Exception:
        return InProcessCronScheduler()
def scheduler_for_profile_mode(provider, *, multiplex_profiles):
    if not multiplex_profiles or isinstance(provider, InProcessCronScheduler):
        return provider
    return InProcessCronScheduler()
`,
	"plugins/__init__.py": "",
	"plugins/cron_providers/__init__.py": `import importlib.util, os
from pathlib import Path
def find_provider_dir(name):
    home = os.environ.get("HERMES_HOME")
    user = Path(home, "plugins", name) if home else None
    if not user or not (user / "__init__.py").exists():
        return None
    return user if "CronScheduler" in (user / "__init__.py").read_text(errors="replace")[:8192] else None
def load_cron_scheduler(name):
    found = find_provider_dir(name)
    if found is None:
        return None
    from cron.scheduler_provider import CronScheduler
    try:
        spec = importlib.util.spec_from_file_location("_hermes_user_cron." + name, found / "__init__.py")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
    except Exception:
        return None
    classes = [v for v in vars(module).values()
               if isinstance(v, type) and issubclass(v, CronScheduler) and v is not CronScheduler]
    return classes[0]() if classes else None
`,
	"gateway/run.py": `import os
from pathlib import Path
def load_gateway_config_for_runner():
    return {}
def _cron_tick_profile_homes(config):
    home = Path(os.environ["HERMES_HOME"])
    named = sorted(p for p in (home / "profiles").iterdir() if p.is_dir()) if (home / "profiles").is_dir() else []
    return [("default", home)] + [(p.name, p) for p in named]
`,
	"hermes_cli/plugin_isolation.py": `import contextlib
@contextlib.contextmanager
def transient_plugin_host(before_stop=None):
    yield
`,
}
