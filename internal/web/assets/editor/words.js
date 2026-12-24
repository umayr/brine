// Written by hand: what comes first, how a block is started, and the Compose
// words. A test holds every name here against the schema.
export const COMMON = {
  Service: ['image', 'ports', 'environment', 'mounts', 'restart', 'healthcheck', 'dependsOn', 'networks', 'command', 'memLimit', 'user', 'labels'],
  DillConfig: ['name', 'engine', 'services', 'volumes', 'networks', 'secrets', 'jobs'],
  Port: ['target', 'published', 'protocol'],
  VolumeMount: ['volume', 'target', 'readOnly'],
  BindMount: ['source', 'target', 'readOnly'],
  HealthCheck: ['test', 'interval', 'timeout', 'retries', 'startPeriod'],
  Dependency: ['service', 'condition'],
  Job: ['image', 'command', 'trigger', 'environment', 'mounts'],
  ContainerSnapshot: ['image', 'save', 'restore', 'keep', 'mounts'],
};

// Text for a new block; ${…} marks a place to tab through.
export const BLOCKS = {
  Port: ['new Port { target = ${80}; published = ${8081} }', 'publish a port'],
  VolumeMount: ['new VolumeMount { volume = "${data}"; target = "${/var/lib/data}" }', 'keep data in a volume'],
  BindMount: ['new BindMount { source = "${./config}"; target = "${/config}" }', 'use a folder from the host'],
  TmpfsMount: ['new TmpfsMount { target = "${/tmp}"; size = ${64}.mib }', 'a folder in memory'],
  Dependency: ['new Dependency { service = "${db}"; condition = "${healthy}" }', 'wait for another service'],
  NetworkAttachment: ['new NetworkAttachment { network = "${backend}" }', 'join a network'],
  Network: ['new Network { name = "${backend}" }', 'declare a network'],
  UpHook: ['new UpHook { job = "${migrate}" }', 'run a job'],
  DownHook: ['new DownHook { job = "${backup}" }', 'run a job'],
  SecretRequirement: ['new SecretRequirement { name = "${db-password}" }', 'declare a secret'],
  SecretGrant: ['new SecretGrant {\n\tname = "${db-password}"\n\ttarget = "/run/secrets/${db-password}"\n}', 'give the container a secret'],
  Device: ['new Device { hostPath = "/dev/${dri}" }', 'pass a device through'],
  ExtraHost: ['new ExtraHost { hostname = "${nas}"; address = "${192.168.1.10}" }', 'add a hosts entry'],
};

// Settings that start with more than an empty block.
export const PROPERTY = {
  healthcheck: 'healthcheck {\n\ttest = new ShellTest { script = "${curl -fsS http://localhost/ || exit 1}" }\n\tinterval = ${30}.s\n\ttimeout = ${5}.s\n\tretries = ${3}\n}',
  snapshot: 'snapshot = new ContainerSnapshot {\n\timage = "${alpine}"\n\tsave = List("${sh}", "-c", "${tar czf /backup/data.tgz /data}")\n\tkeep { count = ${5} }\n}',
  gpus: 'gpus = "${all}"',
};

// A new entry of a mapping, by the mapping's name.
export const ENTRY = {
  services: ['["${web}"] {\n\timage = "${docker.io/library/nginx:alpine}"\n\t${}\n}', 'a service'],
  volumes: ['["${data}"] {}', 'a volume'],
  jobs: ['["${migrate}"] {\n\timage = "${alpine}"\n\tcommand = List("${sh}", "-c", "${echo ready}")\n}', 'a job'],
  environment: ['["${KEY}"] = "${value}"', 'a variable'],
  labels: ['["${key}"] = "${value}"', 'a label'],
};

// Compose word -> [Dill name, what to know], by the class it is typed in.
export const COMPOSE = {
  Service: {
    depends_on: ['dependsOn', 'a list of Dependency'], mem_limit: ['memLimit', 'write 256.mib, not "256m"'], volumes: ['mounts', 'VolumeMount or BindMount'],
    container_name: ['containerName'], network_mode: ['networkMode'], cap_add: ['capAdd'], cap_drop: ['capDrop'], extra_hosts: ['extraHosts'], pull_policy: ['pullPolicy'],
    stop_grace_period: ['stopGracePeriod', 'write 30.s'], stop_signal: ['stopSignal'], working_dir: ['workingDir'], shm_size: ['shmSize'], stdin_open: ['stdinOpen'],
    mem_reservation: ['memReservation'], pids_limit: ['pidsLimit'], cpu_shares: ['cpuShares'], group_add: ['groupAdd'], read_only: ['readOnlyRootFilesystem'],
    dns_search: ['dnsSearch'], dns_opt: ['dnsOptions'], tmpfs: ['mounts', 'TmpfsMount'], security_opt: ['noNewPrivileges', 'only no-new-privileges'],
    runtime: ['gpus', '"all", a number, or names'], pid: ['pidMode'], restart_policy: ['restart'], expose: ['ports', 'a Port without published'],
  },
  HealthCheck: { start_period: ['startPeriod'] },
  DillConfig: { version: ['engine', 'no version line here; say which engine'] },
};

// A whole file to begin from.
const stack = (schema, body) => `amends "${schema}"\n\nconfig {\n\tname = "\${my-stack}"\n\tengine = "docker"\n${body}\n}`;
export const starts = schema => [
  ['A web service', 'one image, one port', stack(schema, '\tservices {\n\t\t["web"] {\n\t\t\timage = "${docker.io/library/nginx:alpine}"\n\t\t\trestart = "unless-stopped"\n\t\t\tports { new Port { target = ${80}; published = ${8081} } }\n\t\t}\n\t}')],
  ['A service and its database', 'volume, start order', stack(schema, '\tvolumes { ["db-data"] {} }\n\tservices {\n\t\t["app"] {\n\t\t\timage = "${ghcr.io/you/app:1.0}"\n\t\t\tdependsOn { new Dependency { service = "db"; condition = "healthy" } }\n\t\t}\n\t\t["db"] {\n\t\t\timage = "docker.io/library/postgres:17"\n\t\t\tmounts { new VolumeMount { volume = "db-data"; target = "/var/lib/postgresql/data" } }\n\t\t}\n\t}')],
  ['A job', 'runs once and finishes', stack(schema, '\tjobs {\n\t\t["${task}"] {\n\t\t\timage = "${alpine}"\n\t\t\tcommand = List("sh", "-c", "${echo ready}")\n\t\t\ttrigger = "manual"\n\t\t}\n\t}\n\tservices {}')],
  ['Just the outline', 'fill it in yourself', stack(schema, '\tservices {\n\t\t${}\n\t}')],
];

// CodeMirror reads ${80} as an empty place numbered 80; number them in order,
// so that the text inside is what is shown.
export function template(text) {
  const seen = new Map();
  return text.replace(/\$\{([^}]*)\}/g, (_, value) => {
    if (!value) return '${}';
    if (!seen.has(value)) seen.set(value, seen.size + 1);
    return `\${${seen.get(value)}:${value}}`;
  });
}
