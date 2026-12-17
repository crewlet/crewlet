# Crewlet's cron provider for Hermes Agent: a scheduler that fires nothing.
#
# A run must bound and account for the agent work it starts, and a job in the
# box's ~/.hermes/cron/jobs.json, whether a model, a person or a script made
# it, fires inside whichever later run's gateway is up: unasked, in a session
# of its own the run's live count never sees (docs/concepts/code-sandbox.md,
# "A run schedules nothing for later"). Hermes's ticker has no off setting
# (0.23.3): cron.provider falls back to the built-in ticker for an empty,
# unknown or unavailable name, and the estop that skips a tick pauses the
# whole agent. A provider is Hermes's own extension point for when a job
# fires, so the run names this one in its overlay and nothing is dispatched.
from cron.scheduler_provider import CronScheduler

NAME = "crewlet_cron_off"


class CrewletCronOff(CronScheduler):
    @property
    def name(self):
        return NAME

    def start(self, stop_event, *, adapters=None, loop=None, interval=60, **_):
        # Blocks as the built-in does, so the gateway's thread lives until its
        # stop, and reads no job.
        stop_event.wait()
