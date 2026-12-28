# Groups

A group is a name, an optional note and an ordered list of stacks that belong
together. A stack can be in several. Manage them under **Settings → Groups**:
make one, choose its stacks, move them up or down, rename it, remove it. Only an
owner changes groups, signed in with a browser session. Removing a group removes
no stack; the question says what else named it.

A deleted stack leaves its groups, and a new stack with its name is not in them.
A stack that cannot be read stays, and is said to be unreadable. Brine keeps 20
groups of up to 50 stacks. If `groups.json` in the data folder cannot be read, no
group is listed or changed.

## The stack list

**Stacks** shows each stack's groups beside its name. Pick a group to see only
its stacks, or press **By group** to gather the list: a stack in two groups is
under both, and those in none come last. The page address and your browser keep
the choice.

## Run a group

**Plan**, **Update**, **Restart**, **Stop** and **Start** under a group open a new
[run](runs.md) of its stacks, in its order. Save it, then plan and run it as any
run; **Plan** is the action **Deploy**. A stop goes from the last stack to the
first. The run keeps the list it was saved with: a later change of the group does
not change it.

## Order when a host starts

The engine itself starts containers that have a restart policy, in its own order.
Brine cannot order that.

Where Brine starts apps itself, after [storage was late](reliability.md), it goes
by the first group, by name, that holds both stacks: the later one is started
once the earlier one runs and is healthy, or two minutes after Brine started it.
An earlier one that Brine has not started is waited for two minutes for each
stack that comes before, and no longer, so no app is left down by the order. If
the groups cannot be read, there is no order.

## Update rule of a group

A group can have an [update rule](deploying.md#updates-by-themselves). Each of its
stacks has it unless it has its own, also a stack added later; the stack's page
says **from the group** and its name. Saving a rule on the stack's page gives it
its own; turning that off gives it the group's again.

A stack in two groups with a rule has none until you choose one on its page. A
stack that can have no rule (from Git, or needing a second person) gets none.
Brine looks once a minute for stacks that changed; it reads only its own files.
A rule it could not save is said beside the stack in the group, with the reason.

[Alerts](alerts.md) can be limited to groups.

## API

| Route | Does |
|---|---|
| `GET /api/groups` | List, with stacks in order; any signed-in role |
| `POST /api/groups`, `PUT /api/groups/{id}` | Save `{"name","note","stacks":["host/name"],"update_rule","version"}`; `version` is the group's, for `PUT` |
| `DELETE /api/groups/{id}?version=N` | Remove |
| `PUT /api/stacks/{host}/{name}/update-rule/group` | Choose `{"group":"…"}` for a stack in two |

Changes need an owner's browser session. `update_rule` is `null` or as for a
stack's [rule](deploying.md#updates-by-themselves).
