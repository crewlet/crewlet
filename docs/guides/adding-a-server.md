# Adding a Server

Another server gives your agents more room, or a place that has what they need: a GPU, a private network, a licensed program. You run one line on it, let it in from the dashboard, and start it. There is no settings file to write and no key to copy, and it takes no SSH, no root and no open port.

**Such a server runs agents and nothing else.** It keeps no copy of the company's data, so it can go at any time. Once you have two of them, [all three can keep the data](fleet.md#growing-from-one-node-to-three), and the company works on while any one is down.

**Where crewlet-operator runs the company on Kubernetes, add a [seat pool](https://github.com/crewlet/crewlet-operator/blob/main/docs/guides/topology.md) instead.** It pins every agent to a pool of its own pods, so none would go to a server that you add here.

## What you need

**You have to be an administrator.** Who gets the company's keys is for a person to decide: no agent can let a server in, nor can Ask Crewlet.

**The server needs:**

- **Crewlet**, in [the release](versions-and-upgrades.md) that your other servers run. See [Installation](../getting-started/installation.md).
- **A way out to the address that you open the dashboard at.** Nothing has to reach the server itself, so it may stand behind NAT.
- **What its agents work with**, such as [the harness of their models](../getting-started/installation.md#a-harness). You can install that later: [no agent goes to a server without what it needs](fleet.md#what-an-agent-needs-of-its-node), and the server's page says what it lacks.

## Adding it

1. **Get the line.** Under **Settings › Nodes**, press **Add a server**, then **Get the line**, and copy it. You see it once. If something would keep the server from joining, or from its work later, it says so there.
2. **Run it on the new server**, in a directory of its own and as the user that is to run Crewlet, not as root:

   ```sh
   mkdir ~/crewlet && cd ~/crewlet
   crewlet join https://crewlet.example.com 7k3m9qxv-…
   ```

   It shows eight characters and waits. If you stop it, the same line goes on where it was.
3. **Let it in.** The server now stands under **New servers** on that page, and in every administrator's Inbox. Compare the characters there with those on its own screen. If they are the same, press **Let it in** and give it a name. It keeps this name among the nodes.
4. **Start it** with the command that it shows then:

   ```sh
   crewlet run /home/crewlet/crewlet/crewlet.yaml
   ```

It is one of the nodes within a minute, and agents go to it as to any other. Have it start with the machine the way your other nodes do. To keep it for certain agents, [change its settings](node-settings.md) to give it a label, and [pin their role to that](satellite-nodes.md#2-pin-the-role).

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
