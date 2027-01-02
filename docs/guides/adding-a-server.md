# Adding a Server

Another server gives your agents more room, or a place that has what they need: a GPU, a private network, a licensed program. You run one line on it and let it in from the dashboard. The line installs Crewlet, and has it start with the machine. There is no settings file to write and no key to copy, and it takes no SSH, no root and no open port.

**Such a server runs agents and nothing else.** It keeps no copy of the company's data, so it can go at any time. To keep the data on several servers, see [Running a Fleet](fleet.md#from-one-node-to-several).

**Where crewlet-operator runs the company on Kubernetes, add a [seat pool](https://github.com/crewlet/crewlet-operator/blob/main/docs/guides/topology.md) instead.** It pins every agent to a pool of its own pods, so none would go to a server that you add here.

## What you need

**You have to be an administrator.** Who gets the company's keys is for a person to decide: no agent can let a server in, nor can Ask Crewlet.

**The server needs:**

- **Linux with glibc and systemd**, such as Debian, Ubuntu or Fedora, **on the processor that your other servers have**. For any other machine, see [Installing Crewlet yourself](#installing-crewlet-yourself).
- **Memory for the runs of your agents.** Their harness decides how much it takes ([Memory lines](../reference/memory.md)). A server with less hears how much that is, before anybody is asked to let it in.
- **`curl`**, which most systems come with.
- **A way out to the address that you open the dashboard at.** Nothing has to reach the server itself, so it may stand behind NAT. Where a proxy in front of the dashboard asks for a sign-in of its own, it has to let `/join.sh`, `/fleet/join/` and `/fleet/link` through without one: the server proves itself to Crewlet.
- **What its agents work with**, such as [the harness of their models](../getting-started/installation.md#a-harness). You can install that later: [no agent goes to a server without what it needs](fleet.md#what-an-agent-needs-of-its-node), and the server's page says what it lacks.

## Adding it

1. **Get the line.** Under **Settings › Nodes**, press **Add a server**, then **Get the line**, and copy it. You see it once. If something would keep the server from joining, or from its work later, it says so there.
2. **Run it on the new server**, as the user that is to run Crewlet, not as root:

   ```sh
   curl -fsS https://crewlet.example.com/join.sh | sh -s -- 7k3m9qxv-…
   ```

   It installs the release that your company runs, from the company's own server. Then it shows eight characters and waits. If you stop it, the same line goes on where it was. Where you open the dashboard over `http`, the line is longer: it checks that nobody changed the script on its way.
3. **Let it in.** The server now stands under **New servers** on that page, and in every administrator's Inbox. Compare the characters there with those on its own screen. If they are the same, press **Let it in** and give it a name. It keeps this name among the nodes.

The line then writes its settings, starts it, and says so. It is one of the nodes within a minute, and agents go to it as to any other. To keep it for certain agents, [change its settings](node-settings.md) to give it a label, and [pin their role to that](satellite-nodes.md#2-pin-the-role).

### From a cloud provider's start-up script

Most providers run a script of yours on a new server, often called *user data*. Put the line at its end, after whatever installs what your agents work with:

```sh
#!/bin/sh
curl -fsS https://crewlet.example.com/join.sh | sh -s -- 7k3m9qxv-…
```

Such a script runs as root. The line then makes an ordinary user, `crewlet`, and Crewlet runs as that one and never as root. The eight characters are in the script's output, which most providers show as the server's console, and which cloud-init keeps in `/var/log/cloud-init-output.log`.

### What the line leaves on the machine

| | Run as an ordinary user | Run as root |
|---|---|---|
| Crewlet's settings and its data | `~/crewlet` | `/var/lib/crewlet` |
| Its programs | `~/crewlet/bin` | `/opt/crewlet` |
| What has systemd run it | `~/.config/systemd/user/crewlet.service` | `/etc/systemd/system/crewlet.service` |
| What it says | `journalctl --user -u crewlet` | `journalctl -u crewlet` |

**An ordinary user's programs end when that user signs out**, unless the machine lets them stay. The line asks for that. Where only an administrator may allow it, the line says so, with the command.

**What an agent's run finds is what your shell found when you ran the line**: the service keeps that `PATH`, with `~/.local/bin` before it, and the proxy that your shell was set to. After you install something in another place, run the line once more.

**Run once more, the line does what is left to do.** With a new line from the dashboard, it also brings a server to the release that the company runs by then. That restarts Crewlet, which has its agents finish first. A release that wouldn't start with the server's settings isn't installed: the line says why, and the server goes on with the one it has.

**To take Crewlet off the machine**, [remove the node](fleet.md#removing-a-node), stop it with `systemctl --user disable --now crewlet`, and delete all of the above. As root, leave `--user` out.

### Installing Crewlet yourself

The line brings programs for the system and the processor of the server that makes it. On any other machine, such as a Mac or an ARM server beside Intel ones, [install Crewlet](../getting-started/installation.md) in [the release](versions-and-upgrades.md) that your other servers run. Then give it the same code, which is the last word of the line, in a directory of its own:

```sh
mkdir ~/crewlet && cd ~/crewlet
crewlet join https://crewlet.example.com 7k3m9qxv-…
```

It asks to be let in as above, and then shows the command that starts it. Have it start with the machine the way your other nodes do. Where the company's server has nothing to give, because it isn't a Linux one, the dashboard shows this command itself.

## What it is given

**A settings file, `crewlet.yaml`, that only its own user can read.** It names [the role `seats`](fleet.md#node-roles), where the company is, and what [all nodes should have alike](node-settings.md#changing-a-setting). **The company's keys are in it**, and they open [everything that the company has sealed](satellite-nodes.md#what-a-satellite-holds). So let a server in only where you would trust it with that.

**What your other servers have for themselves, it has to get as well:**

| What it isn't given | What to do |
|---|---|
| A `${VAR}` of the company's settings that stands in another server's own environment. **Add a server** names each | Store it under **Settings › Secrets**, where every server finds it |
| A harness's sign-in that was made on another server | Sign it in on this one too, with [`crewlet llm login`](../reference/cli.md#crewlet-llm) |
| The company's bucket, where another server signs in to it by what its machine is, such as an AWS role | Give the new machine such a role |

## What a line is good for

- **For one server, within an hour.** It belongs to the first that asks with it, which then waits for you for up to a day.
- **For asking, and no more.** Whoever gets hold of a line can ask with it too, and has nothing until you let them in. That is why you compare the characters: they tell which machine asks.
- **The settings reach that server alone.** They are sealed for it, so nothing in between can read them, over `http` either. The line itself has no such seal: where you open the dashboard over `http`, whoever listens in can read it as you do.

## If it is not to join after all

Under **New servers**:

- **Withdraw** ends a line that no server has used.
- **Turn away** tells a server no, and it stops asking.
- **Forget** takes one off the list that has its settings already. **It keeps them, and the company's keys with them.** Where somebody else may have those, [change the keys](../concepts/secret-store.md#where-somebody-else-may-have-a-key).

One that has started is a node: [remove it](fleet.md#removing-a-node).

## Where there is no line

**Where `secrets.vault` holds the company's keys**, they go into no settings file, so the dashboard makes no line. [Set the server up by hand](satellite-nodes.md#set-it-up), with a sign-in of its own to Vault.
