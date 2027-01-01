const group = (label, ...slugs) => ({ label, collapsed: label !== 'Start', items: slugs });

export const sidebar = [
  group('Start', 'start/what', 'start/why-pkl', 'start/showcase', 'start/compare', 'start/install', 'start/first-stack', 'start/how-a-deploy-works', 'start/getting-around', 'start/bring-in', 'start/from-compose'),
  group('Stacks', 'stacks/page', 'stacks/editor', 'stacks/deploy', 'stacks/going-back', 'stacks/file-versions', 'stacks/git-access', 'stacks/variables', 'stacks/secrets', 'stacks/jobs', 'stacks/scheduled-jobs', 'stacks/running-jobs', 'stacks/hooks', 'stacks/data', 'stacks/keep-running', 'stacks/git', 'stacks/catalog', 'stacks/groups', 'stacks/move', 'stacks/move-by-hand', 'stacks/remove'),
  group('Updates and backups', 'updates/images', 'updates/registries', 'backups/daily', 'backups/data', 'backups/offsite', 'backups/brine', 'backups/server-died'),
  group('Hosts', 'hosts/add', 'hosts/settings', 'hosts/maintenance', 'hosts/containers', 'hosts/resources', 'hosts/podman', 'hosts/proxmox-lxc'),
  group('People and access', 'access/sign-in', 'access/provider', 'access/people', 'access/tokens', 'access/audit', 'access/https', 'access/security'),
  group('Alerts and automation', 'automation/alerts', 'automation/routines', 'automation/webhooks', 'automation/coding-agents', 'automation/command-line', 'automation/metrics'),
  group('Recipes', 'recipes/basics', 'recipes/services', 'recipes/networks', 'recipes/data', 'recipes/blocks', 'recipes/sharing', 'recipes/fields'),
  group('Dill', 'dill/start', 'dill/commands', 'dill/from-compose', 'dill/from-quadlet', 'dill/failures', 'dill/output'),
  group('Reference', 'reference/needs', 'reference/flags', 'reference/settings-file', 'reference/secret-stores', 'reference/api', 'reference/upgrade', 'reference/remove', 'reference/limits', 'reference/troubleshooting'),
];
