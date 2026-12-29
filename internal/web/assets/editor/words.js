// Written by hand: what comes first, how a block is started, and the Compose
// words. A test holds every name here against the schema.
export const COMMON = {
  Service: ['image', 'ports', 'environment', 'mounts', 'restart', 'healthcheck', 'dependsOn', 'networks', 'command', 'memLimit', 'user', 'labels'],
  Recipe: ['name', 'engine', 'services', 'volumes', 'networks', 'secrets', 'jobs'],
  Port: ['target', 'published', 'protocol'],
  Mount: ['volume', 'bind', 'tmpfs', 'readOnly'],
  Logging: ['driver', 'maxSize', 'maxFile'],
  HealthCheck: ['test', 'interval', 'timeout', 'retries', 'startPeriod'],
  Dependency: ['condition'],
  Job: ['image', 'command', 'trigger', 'environment', 'mounts'],
  ContainerSnapshot: ['image', 'save', 'restore', 'keep', 'mounts'],
};

// What only some kinds of mount take, by the setting that says the kind.
export const KINDS = {
  volume: ['readOnly'],
  bind: ['readOnly', 'propagation', 'relabel', 'expect', 'owner'],
  tmpfs: ['size', 'mode', 'noexec', 'nosuid', 'nodev'],
};

// The settings that name something the recipe declares, and the section that
// declares it: as the value, or as the entries of the block.
export const REFERS = {
  Mount: { volume: 'volumes' },
  ServiceNetwork: { service: 'services' },
  Service: { dependsOn: 'services', networks: 'networks', secrets: 'secrets' },
  Job: { dependsOn: 'services', afterJobs: 'jobs', networks: 'networks', secrets: 'secrets' },
  ContainerSnapshot: { secrets: 'secrets' },
  LifecycleHooks: { beforeUp: 'jobs', check: 'jobs', afterUp: 'jobs', beforeDown: 'jobs', afterDown: 'jobs' },
};

// The kinds of mount: the setting that says it, a usual path, what is written
// and a word about it.
const MOUNTS = [
  ['volume', '${/var/lib/data}', 'volume = "${data}"', 'keep data in a volume'],
  ['bind', '${/config}', 'bind = "${./config}"', 'use a folder from the host'],
  ['tmpfs', '${/tmp}', 'tmpfs = true; size = ${64}.mib', 'a folder in memory'],
];

// Text for a new item of a list; ${…} marks a place to tab through.
export const BLOCKS = {
  Device: ['new { hostPath = "/dev/${dri}" }', 'pass a device through'],
  ExtraHost: ['new { hostname = "${nas}"; address = "${192.168.1.10}" }', 'add a hosts entry'],
};

// Blocks in place of `["name"] = `, by class: what the row says, the text and a
// word about it.
export const ROWS = {
  Mount: MOUNTS.map(([kind, , body, note]) => [`{ ${kind} }`, ` { ${body} }`, note]),
  Ulimit: [['{ soft; hard }', ' { soft = ${1024}; hard = ${2048} }', 'two limits']],
};

// Settings that start with more than an empty block.
export const PROPERTY = {
  healthcheck: 'healthcheck {\n\ttest = "${curl -fsS http://localhost/ || exit 1}"\n\tinterval = ${30}.s\n\ttimeout = ${5}.s\n\tretries = ${3}\n}',
  snapshot: 'snapshot {\n\timage = "${alpine}"\n\tsave { "${sh}"; "-c"; "${tar czf /backup/data.tgz /data}" }\n\tkeep { count = ${5} }\n}',
  gpus: 'gpus = "${all}"',
  logging: 'logging {\n\tdriver = "${json-file}"\n\tmaxSize = ${10}.mib\n\tmaxFile = ${3}\n}',
};

// New entries of a mapping, by the mapping's name: what the row says, the text
// and a word about it.
const entry = (text, note, label = '["…"]') => [label, text, note];
export const ENTRY = {
  services: [entry('["${web}"] {\n\timage = "${docker.io/library/nginx:alpine}"\n\t${}\n}', 'a service')],
  volumes: [entry('["${data}"] {}', 'a volume')],
  networks: [entry('["${backend}"] {}', 'a network')],
  jobs: [entry('["${migrate}"] {\n\timage = "${alpine}"\n\tcommand { "${sh}"; "-c"; "${echo ready}" }\n}', 'a job')],
  environment: [entry('["${KEY}"] = "${value}"', 'a variable')],
  labels: [entry('["${key}"] = "${value}"', 'a label')],
  ports: [entry('["${web}"] { target = ${80}; published = ${8080} }', 'publish a port')],
  mounts: MOUNTS.map(([kind, path, body, note]) => entry(`["${path}"] { ${body} }`, note, `["…"] { ${kind} }`)),
  dependsOn: [entry('["${db}"] {}', 'wait for another service')],
  secrets: [entry('["${db-password}"] {}', 'give the container a secret')],
  beforeUp: [entry('["${migrate}"] {}', 'run a job')],
  afterUp: [entry('["${migrate}"] {}', 'run a job')],
};

// Compose word -> [Dill name, what to know], by the class it is typed in.
export const COMPOSE = {
  Service: {
    depends_on: ['dependsOn', 'an entry for each service'], mem_limit: ['memLimit', 'write 256.mib, not "256m"'], volumes: ['mounts', 'by the path in the container'],
    container_name: ['containerName'], network_mode: ['network'], cap_add: ['capAdd'], cap_drop: ['capDrop'], extra_hosts: ['extraHosts'], pull_policy: ['pullPolicy'],
    stop_grace_period: ['stopGracePeriod', 'write 30.s'], stop_signal: ['stopSignal'], working_dir: ['workingDir'], shm_size: ['shmSize'], stdin_open: ['stdinOpen'],
    mem_reservation: ['memReservation'], pids_limit: ['pidsLimit'], cpu_shares: ['cpuShares'], group_add: ['groupAdd'], read_only: ['readOnlyRootFilesystem'],
    dns_search: ['dnsSearch'], dns_opt: ['dnsOptions'], tmpfs: ['mounts', 'tmpfs = true'], security_opt: ['noNewPrivileges', 'only no-new-privileges'],
    runtime: ['gpus', '"all", a number, or names'], pid: ['pidMode'], restart_policy: ['restart'], expose: ['ports', 'a port without published'],
  },
  HealthCheck: { start_period: ['startPeriod'] },
  Recipe: { version: ['engine', 'no version line here; say which engine'] },
};

// What dill:helpers offers, as it is written; value is the second value of
// variable, which decides its type.
export const HELPERS = {
  variable: value => `variable("\${}", ${value})`,
  required: () => 'required("${}")',
  optional: () => 'optional("${}")',
  restic: () => 'restic',
  rclone: () => 'rclone',
};

// A whole file to begin from.
const stack = (schema, body) => `amends "${schema}"\n\nname = "\${my-stack}"\nengine = "docker"\n${body}\n`;
export const starts = schema => [
  ['A web service', 'one image, one port', stack(schema, 'services {\n\t["web"] {\n\t\timage = "${docker.io/library/nginx:alpine}"\n\t\trestart = "unless-stopped"\n\t\tports { ["web"] { target = ${80}; published = ${8081} } }\n\t}\n}')],
  ['A service and its database', 'volume, start order', stack(schema, 'volumes { ["db-data"] {} }\nservices {\n\t["app"] {\n\t\timage = "${ghcr.io/you/app:1.0}"\n\t\tdependsOn { ["db"] { condition = "healthy" } }\n\t}\n\t["db"] {\n\t\timage = "docker.io/library/postgres:17"\n\t\tmounts { ["/var/lib/postgresql/data"] { volume = "db-data" } }\n\t\thealthcheck { test { "pg_isready"; "-U"; "postgres" } }\n\t}\n}')],
  ['A job', 'runs once and finishes', stack(schema, 'jobs {\n\t["${task}"] {\n\t\timage = "${alpine}"\n\t\tcommand { "sh"; "-c"; "${echo ready}" }\n\t\ttrigger = "manual"\n\t}\n}')],
  ['Just the outline', 'fill it in yourself', stack(schema, 'services {\n\t${}\n}')],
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
