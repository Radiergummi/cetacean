export interface Node {
  "@id"?: string;
  "@type"?: string;
  ID: string;
  Version: { Index: number };
  Spec: {
    Role?: "worker" | "manager" | undefined;
    Availability?: string | undefined;
    Labels: Record<string, string> | null;
  };
  Description: {
    Hostname?: string | undefined;
    Platform: { Architecture?: string; OS?: string };
    Resources: { NanoCPUs?: number; MemoryBytes?: number };
    Engine: { EngineVersion?: string };
  };
  Status: {
    State?: string | undefined;
    Message?: string | undefined;
    Addr?: string | undefined;
  };
  ManagerStatus?: {
    Leader?: boolean | undefined;
    Reachability?: string | undefined;
    Addr?: string | undefined;
  };
}

export interface Service {
  ID: string;
  Version: { Index: number };
  CreatedAt?: string | undefined;
  UpdatedAt?: string | undefined;
  Spec: {
    Name: string;
    Labels: Record<string, string> | null;
    TaskTemplate?: {
      ContainerSpec?: {
        Image?: string | undefined;
        Command?: string[] | null | undefined;
        Args?: string[] | null | undefined;
        Env?: string[] | null | undefined;
        Dir?: string | undefined;
        User?: string | undefined;
        Hostname?: string | undefined;
        Init?: boolean | undefined;
        StopSignal?: string | undefined;
        StopGracePeriod?: number | undefined;
        ReadOnly?: boolean | undefined;
        TTY?: boolean | undefined;
        Groups?: string[] | null | undefined;
        Hosts?: string[] | null | undefined;
        DNSConfig?:
          | {
              Nameservers?: string[] | null | undefined;
              Search?: string[] | null | undefined;
              Options?: string[] | null | undefined;
            }
          | undefined;
        CapabilityAdd?: string[] | null | undefined;
        CapabilityDrop?: string[] | null | undefined;
        Healthcheck?:
          | {
              Test?: string[] | null | undefined;
              Interval?: number | undefined;
              Timeout?: number | undefined;
              Retries?: number | undefined;
              StartPeriod?: number | undefined;
              StartInterval?: number | undefined;
            }
          | undefined;
        Configs?: Array<{
          ConfigID: string;
          ConfigName: string;
          File?: { Name: string; UID: string; GID: string; Mode: number } | undefined;
        }> | null;
        Secrets?: Array<{
          SecretID: string;
          SecretName: string;
          File?: { Name: string; UID: string; GID: string; Mode: number } | undefined;
        }> | null;
        Mounts?: ServiceMount[] | null | undefined;
      } | null;
      Resources?: {
        Limits?: { NanoCPUs?: number; MemoryBytes?: number; Pids?: number } | undefined;
        Reservations?:
          | {
              NanoCPUs?: number;
              MemoryBytes?: number;
              GenericResources?: GenericResource[] | undefined;
            }
          | undefined;
      };
      RestartPolicy?: {
        Condition?: string | undefined;
        Delay?: number | undefined;
        MaxAttempts?: number | undefined;
        Window?: number | undefined;
      };
      Placement?: {
        Constraints?: string[] | null | undefined;
        Preferences?: Array<{ Spread?: { SpreadDescriptor: string } }> | null | undefined;
        MaxReplicas?: number | undefined;
      };
      LogDriver?: { Name?: string; Options?: Record<string, string> } | undefined;
      Networks?: Array<{ Target?: string; Aliases?: string[] | null }> | null | undefined;
    };
    Mode: {
      Replicated?: { Replicas?: number } | undefined;
      Global?: Record<string, never> | undefined;
      ReplicatedJob?:
        | { MaxConcurrent?: number | undefined; TotalCompletions?: number | undefined }
        | undefined;
      GlobalJob?: Record<string, never> | undefined;
    };
    UpdateConfig?: {
      Parallelism: number;
      Delay?: number | undefined;
      FailureAction?: string | undefined;
      Monitor?: number | undefined;
      MaxFailureRatio?: number | undefined;
      Order?: string | undefined;
    };
    RollbackConfig?: {
      Parallelism: number;
      Delay?: number | undefined;
      FailureAction?: string | undefined;
      Monitor?: number | undefined;
      MaxFailureRatio?: number | undefined;
      Order?: string | undefined;
    };
    EndpointSpec?: {
      Mode?: string | undefined;
      Ports?: Array<{
        Protocol?: string | undefined;
        TargetPort?: number | undefined;
        PublishedPort?: number | undefined;
        PublishMode?: string | undefined;
      }> | null;
    };
  };
  Endpoint?: {
    Ports?: Array<{
      Protocol?: string | undefined;
      TargetPort?: number | undefined;
      PublishedPort?: number | undefined;
      PublishMode?: string | undefined;
    }> | null;
    VirtualIPs?: Array<{
      NetworkID?: string | undefined;
      Addr?: string | undefined;
    }> | null;
  };
  PreviousSpec?: Service["Spec"] | undefined;
  UpdateStatus?: {
    State?: string | undefined;
    StartedAt?: string | undefined;
    CompletedAt?: string | undefined;
    Message?: string | undefined;
  };
  /** A job's run counter: bumped each time the job is executed again. */
  JobStatus?:
    | {
        JobIteration: { Index?: number | undefined };
        LastExecution?: string | undefined;
      }
    | undefined;
}

/**
 * The service's image tag names a newer image in its registry than the digest
 * the service runs. `suggestedImage` is the tag pinned to that newer digest.
 */
export interface ImageUpdate {
  image: string;
  currentDigest: string;
  latestDigest: string;
  suggestedImage: string;
  checkedAt: string;
}

export interface ServiceListItem extends Service {
  "@id"?: string;
  "@type"?: string;
  RunningTasks: number;
  /** Replicas, a global service's eligible nodes, or a job's completion target. */
  DesiredTasks: number;
  /** A job's current run only. */
  CompletedTasks?: number | undefined;
  /** A job's current run only; a rejected task counts. */
  FailedTasks?: number | undefined;
  ImageUpdate?: ImageUpdate | undefined;
}

export interface Task {
  "@id"?: string;
  "@type"?: string;
  ID: string;
  Version: { Index: number };
  CreatedAt: string;
  ServiceID: string;
  NodeID?: string | undefined;
  ServiceName?: string | undefined;
  NodeHostname?: string | undefined;
  Slot?: number | undefined;
  /** The service's JobStatus.JobIteration when this task was created; jobs only. */
  JobIteration?: { Index?: number | undefined } | undefined;
  Status: {
    Timestamp: string;
    State: string;
    Message?: string | undefined;
    Err?: string | undefined;
    ContainerStatus?: {
      ContainerID: string;
      ExitCode: number;
    };
    PortStatus?: {
      Ports?: { PublishMode?: string | undefined }[] | undefined;
    };
  };
  DesiredState: string;
  Spec: {
    ContainerSpec?: {
      Image?: string | undefined;
    } | null;
    RestartPolicy?: RestartPolicy | undefined;
  };
  NetworksAttachments?: { Network: { ID: string } }[] | undefined;
}

export interface Config {
  "@id"?: string;
  "@type"?: string;
  ID: string;
  Version: { Index: number };
  CreatedAt: string;
  UpdatedAt: string;
  Spec: {
    Name: string;
    Labels: Record<string, string> | null;
    Data?: string | undefined;
  };
}

export interface Secret {
  "@id"?: string;
  "@type"?: string;
  ID: string;
  Version: { Index: number };
  CreatedAt: string;
  UpdatedAt: string;
  Spec: {
    Name: string;
    Labels: Record<string, string> | null;
  };
}

/**
 * What a config or secret list item adds: the logical resource it is one
 * version of, when other versions are readable, whether it is the newest of
 * them and how many older ones there are, and how many services use it.
 */
export interface VersionedListItem {
  VersionOf?: string | undefined;
  VersionInferred?: boolean | undefined;
  NewestVersion?: boolean | undefined;
  /**
   * An older version a service's current spec uses, which a listing shows by default.
   */
  InUse?: boolean | undefined;
  /**
   * On the newest version, how many older ones no current spec uses.
   */
  OlderVersions?: number | undefined;
  UsedBy: number;
}

export type ConfigListItem = Config & VersionedListItem;
export type SecretListItem = Secret & VersionedListItem;

export interface Network {
  "@id"?: string;
  "@type"?: string;
  Id: string; // Docker SDK: network.Summary uses "Id" not "ID"
  Name: string;
  Created: string;
  Driver: string;
  Scope: string;
  EnableIPv6: boolean;
  Internal: boolean;
  Attachable: boolean;
  Ingress: boolean;
  IPAM: {
    Driver?: string | undefined;
    Config: Array<{ Subnet?: string; Gateway?: string; IPRange?: string }> | null;
  };
  Options: Record<string, string> | null;
  Labels: Record<string, string> | null;
  /**
   * Present on list items only, for a network with an address figure.
   */
  Addresses?: NetworkAddresses | undefined;
}

/**
 * How much of a network's IPv4 address pool is in use. `used` is `vips`,
 * `taskAddresses` and `loadBalancers` together.
 */
export interface NetworkAddresses {
  usable: number;
  used: number;
  vips: number;
  taskAddresses: number;
  loadBalancers: number;
  excludesAttachedContainers: boolean;
}

export interface Volume {
  "@id"?: string;
  "@type"?: string;
  Name: string;
  Driver: string;
  Labels: Record<string, string> | null;
  Mountpoint: string;
  Scope: string;
  Options: Record<string, string> | null;
  CreatedAt?: string | undefined;
}

export interface Stack {
  "@id"?: string;
  "@type"?: string;
  name: string;
  services: string[];
  configs: string[];
  secrets: string[];
  networks: string[];
  volumes: string[];
}

export interface CollectionResponse<T> {
  items: T[];
  total: number;
  limit: number;
  offset: number;
}

/**
 * One value a change moved: a task's or node's `state`, a node's
 * `availability`, a service's `update_state`, `replicas` or `image`. Later
 * servers add fields; skip one you don't know.
 */
export interface Transition {
  field: string;
  from?: string | undefined;
  to: string;

  /** When Docker says the value was reached; only a task's state has it. */
  at?: string | undefined;
}

/**
 * What draining a node would do: each service with a task on it is `movable`
 * (with an edge to every node that could take it), `stranded` (`detail` says
 * why), or `global`. Candidate nodes appear as `node` vertices.
 */
export interface DrainImpact {
  view: "drain-impact";
  subject?: string | undefined;
  note?: string | undefined;
  nodes: {
    id: string;
    label: string;
    type: string;
    detail?: string | undefined;
    state?: string | undefined;
  }[];
  edges: { source: string; target: string }[];
}

export interface HistoryEntry {
  "@id"?: string;
  "@type"?: string;
  id: number;

  /**
   * `change`; `gap` for a window nobody watched, from `timestamp` to
   * `until`; or `annotation` for a note, a range when it has `until`. Later
   * servers add kinds; skip one you don't know.
   */
  kind: string;
  timestamp: string;
  until?: string | undefined;

  /**
   * On a gap, when the changes recovered from Docker's event log become
   * complete for everything but tasks; absent when none were.
   */
  recoveredFrom?: string | undefined;

  /** A change read back from Docker's event log after a gap, not watched. */
  recovered?: boolean | undefined;
  type: string;
  action: string;
  resourceId: string;
  name: string;

  /** What the change moved; absent when it moved none of the known values. */
  transitions?: Transition[] | undefined;

  /** Docker's error on a task that reached a failure state. */
  error?: string | undefined;
  actor?: HistoryActor | undefined;

  /** An annotation's fields; absent on other kinds. */
  text?: string | undefined;
  tags?: string[] | undefined;
  resources?: AnnotationResource[] | undefined;
  updated?: string | undefined;
  editor?: HistoryActor | undefined;
}

/**
 * Where a new annotation belongs: one resource, or the whole cluster.
 */
export type AnnotationScope =
  | { type: "service" | "stack" | "node"; id: string; name: string }
  | "cluster";

/**
 * The body of `POST /annotations`; no `resources` makes it cluster-wide.
 */
export interface NewAnnotation {
  text: string;
  tags: string[];
  timestamp: string;
  until?: string | undefined;
  resources?: { type: "service" | "stack" | "node"; id: string }[] | undefined;
}

/**
 * One annotation, as `GET /annotations/{id}` returns it under `annotation`.
 */
export interface Annotation {
  id: number;
  timestamp: string;
  until?: string | undefined;
  text: string;
  tags: string[];
  resources: AnnotationResource[];
  actor?: HistoryActor | undefined;
  updated?: string | undefined;
  editor?: HistoryActor | undefined;
}

/**
 * A tag in use, with how many annotations the caller may read carry it.
 */
export interface AnnotationTag {
  tag: string;
  count: number;
}

/**
 * The filters `GET /annotations` takes.
 */
export interface AnnotationFilters {
  tags?: string[] | undefined;
  matchAny?: boolean | undefined;
  authors?: string[] | undefined;
  search?: string | undefined;
  limit?: number | undefined;
}

/**
 * A resource an annotation names; a stack's ID is its name.
 */
export interface AnnotationResource {
  type: "service" | "stack" | "node";
  id: string;
  name: string;
  /** Set when the cluster no longer holds the resource. */
  removed?: boolean | undefined;
}

/**
 * Who made a change through Cetacean; absent for a change made elsewhere.
 */
export interface HistoryActor {
  subject: string;
  name?: string | undefined;
  provider: string;
  client?: string | undefined;
  transport: "dashboard" | "rest" | "mcp";
}

export interface StackDetail {
  name: string;
  services: Service[];
  configs: Config[];
  secrets: Secret[];
  networks: Network[];
  volumes: Volume[];
}

export interface StackResponse {
  stack: StackDetail;
  links?: ServiceLink[] | undefined;
}

export interface SpecChange {
  field: string;
  old?: string | undefined;
  new?: string | undefined;
}

export interface ServiceRef {
  id: string;
  name: string;
  /**
   * Only the service's previous spec names the config or secret: a rollback needs it.
   */
  rollback?: boolean | undefined;
}

export interface TraefikTLSDomain {
  main: string;
  sans?: string[] | undefined;
}

export interface TraefikRouter {
  name: string;
  rule?: string | undefined;
  entrypoints?: string[] | undefined;
  tls?: {
    certResolver?: string | undefined;
    domains?: TraefikTLSDomain[] | undefined;
    options?: string | undefined;
  };
  middlewares?: string[] | undefined;
  service?: string | undefined;
  priority?: number | undefined;
}

export interface TraefikService {
  name: string;
  port?: number | undefined;
  scheme?: string | undefined;
}

export interface TraefikMiddleware {
  name: string;
  type: string;
  config?: Record<string, string> | undefined;
}

export interface TraefikIntegration {
  name: "traefik";
  enabled: boolean;
  labels: string[];
  routers?: TraefikRouter[] | undefined;
  services?: TraefikService[] | undefined;
  middlewares?: TraefikMiddleware[] | undefined;
}

export interface ShepherdIntegration {
  name: "shepherd";
  enabled: boolean;
  labels: string[];
  authConfig?: string | undefined;
}

export interface CronjobIntegration {
  name: "swarm-cronjob";
  enabled: boolean;
  labels: string[];
  schedule?: string | undefined;
  skipRunning?: boolean | undefined;
  replicas?: number | undefined;
  registryAuth?: boolean | undefined;
  queryRegistry?: boolean | undefined;
}

export interface DiunIntegration {
  name: "diun";
  enabled: boolean;
  labels: string[];
  watchRepo?: boolean | undefined;
  notifyOn?: string | undefined;
  maxTags?: number | undefined;
  includeTags?: string | undefined;
  excludeTags?: string | undefined;
  sortTags?: string | undefined;
  regopt?: string | undefined;
  hubLink?: string | undefined;
  platform?: string | undefined;
  metadata?: Record<string, string> | undefined;
}

export interface CaddyIntegration {
  name: "caddy";
  enabled: boolean;
  labels: string[];
  caddyfile: string;
}

export interface DocoCDJob {
  enabled: boolean;
  schedule?: string | undefined;
  executionMode?: string | undefined;
  skipRunning?: boolean | undefined;
  lastRun?: string | undefined;
  nextRun?: string | undefined;
}

export interface DocoCDIntegration {
  name: "doco-cd";
  enabled: boolean;
  labels: string[];
  deployment?: string | undefined;
  source?: string | undefined;
  repository?: string | undefined;
  sourceUrl?: string | undefined;
  ref?: string | undefined;
  commit?: string | undefined;
  commitUrl?: string | undefined;
  trigger?: string | undefined;
  deployedAt?: string | undefined;
  version?: string | undefined;
  certExpiry?: string | undefined;
  job?: DocoCDJob | undefined;
}

export interface GantryIntegration {
  name: "gantry";
  enabled: boolean;
  labels: string[];
  authConfig?: string | undefined;
  manifestCmd?: string | undefined;
  manifestOptions?: string | undefined;
  rollbackOnFailure?: boolean | undefined;
  rollbackOptions?: string | undefined;
  updateJobs?: boolean | undefined;
  updateOptions?: string | undefined;
  updateTimeoutSeconds?: number | undefined;
}

export interface DeploymentActionIntegration {
  name: "docker-swarm-deployment-action";
  enabled: boolean;
  labels: string[];
  version?: string | undefined;
  repository?: string | undefined;
  repositoryUrl?: string | undefined;
  ref?: string | undefined;
  commit?: string | undefined;
  commitUrl?: string | undefined;
  runUrl?: string | undefined;
  actor?: string | undefined;
  monitor?: boolean | undefined;
  monitorTimeoutSeconds?: number | undefined;
  healthCheckWarnings?: boolean | undefined;
}

export type Integration =
  | TraefikIntegration
  | ShepherdIntegration
  | CronjobIntegration
  | DiunIntegration
  | CaddyIntegration
  | DocoCDIntegration
  | GantryIntegration
  | DeploymentActionIntegration;

/**
 * A custom link from a `cetacean.link.<id>` service label. Exactly one of
 * `href` and `text` is set: `href` only for an http(s) URL.
 */
export interface ServiceLink {
  id: string;
  title: string;
  href?: string | undefined;
  text?: string | undefined;

  /**
   * The member services declaring the link, on a stack's links only.
   */
  services?: string[] | undefined;
}

export interface ServiceDetail {
  service: Service;
  changes?: SpecChange[] | undefined;
  integrations?: Integration[] | undefined;
  links?: ServiceLink[] | undefined;
  imageUpdate?: ImageUpdate | undefined;
}

export interface ConfigDetail {
  config: Config;
  services: ServiceRef[] | null;
  versionOf?: string | undefined;
  versionInferred?: boolean | undefined;
  newestVersion?: boolean | undefined;
  inUse?: boolean | undefined;
  olderVersions?: number | undefined;
  usedBy: number;
}

export interface SecretDetail {
  secret: Secret;
  services: ServiceRef[] | null;
  versionOf?: string | undefined;
  versionInferred?: boolean | undefined;
  newestVersion?: boolean | undefined;
  inUse?: boolean | undefined;
  olderVersions?: number | undefined;
  usedBy: number;
}

/**
 * A secret an agent asked the person to enter here: everything but the value.
 */
export interface SecretEntry {
  id: string;
  name: string;
  labels: Record<string, string>;
  encoding: "utf8" | "base64";
  expiresAt: string;
}

export interface NetworkDetail {
  network: Network;
  services: ServiceRef[] | null;
  addresses?: NetworkAddresses | undefined;
}

export interface VolumeDetail {
  volume: Volume;
  services: ServiceRef[] | null;
}

export interface StackSummary {
  "@id"?: string;
  "@type"?: string;
  name: string;
  serviceCount: number;
  configCount: number;
  secretCount: number;
  networkCount: number;
  volumeCount: number;
  desiredTasks: number;
  tasksByState: Record<string, number>;
  updatingServices: number;
  memoryLimitBytes: number;
  cpuLimitCores: number;
  memoryUsageBytes: number;
  cpuUsagePercent: number;
}

// Global search
export type SearchResourceType =
  | "services"
  | "stacks"
  | "nodes"
  | "tasks"
  | "configs"
  | "secrets"
  | "networks"
  | "volumes";

export interface SearchResult {
  id: string;
  name: string;
  detail: string;
  state?: string | undefined;
}

export interface SearchResponse {
  query: string;
  results: Partial<Record<SearchResourceType, SearchResult[]>>;
  counts: Partial<Record<SearchResourceType, number>>;
  total: number;
}

export interface SwarmInfo {
  swarm: {
    ID: string;
    CreatedAt: string;
    UpdatedAt: string;
    Spec: {
      Name?: string | undefined;
      Labels: Record<string, string> | null;
      Orchestration: { TaskHistoryRetentionLimit?: number };
      Raft: {
        SnapshotInterval?: number | undefined;
        KeepOldSnapshots?: number | undefined;
        LogEntriesForSlowFollowers?: number | undefined;
        ElectionTick: number;
        HeartbeatTick: number;
      };
      Dispatcher: { HeartbeatPeriod?: number };
      CAConfig: {
        NodeCertExpiry?: number | undefined;
        ExternalCAs?: Array<{
          Protocol: string;
          URL: string;
          Options?: Record<string, string> | undefined;
        }> | null;
        ForceRotate?: number | undefined;
      };
      TaskDefaults: {
        LogDriver?: { Name?: string; Options?: Record<string, string> } | undefined;
      };
      EncryptionConfig: { AutoLockManagers: boolean };
    };
    TLSInfo: {
      TrustRoot?: string | undefined;
      CertIssuerSubject?: string | undefined;
      CertIssuerPublicKey?: string | undefined;
    };
    RootRotationInProgress: boolean;
    DefaultAddrPool: string[] | null;
    SubnetSize: number;
    DataPathPort: number;
    JoinTokens: { Worker: string; Manager: string };
  };
  managerAddr: string;
}

export interface PluginPrivilege {
  Name: string;
  Description: string;
  Value: string[] | null;
}

export interface PluginMount {
  Name: string;
  Description: string;
  Settable: string[] | null;
  Source: string | null;
  Destination: string;
  Type: string;
  Options: string[] | null;
}

export interface PluginDevice {
  Name: string;
  Description: string;
  Settable: string[] | null;
  Path: string | null;
}

export interface PluginEnv {
  Name: string;
  Description: string;
  Settable: string[] | null;
  Value: string | null;
}

export interface Plugin {
  "@id"?: string;
  "@type"?: string;
  Id?: string | undefined;
  Name: string;
  Enabled: boolean;
  PluginReference?: string | undefined;
  Settings: {
    Mounts: PluginMount[] | null;
    Env: string[] | null;
    Args: string[] | null;
    Devices: PluginDevice[] | null;
  };
  Config: {
    DockerVersion?: string | undefined;
    Description: string;
    Documentation?: string | undefined;
    Entrypoint: string[] | null;
    WorkDir: string;
    User?: { UID?: number; GID?: number } | undefined;
    Interface: {
      Types: string[] | null;
      Socket: string;
    };
    Network: { Type: string };
    Linux: {
      Capabilities: string[] | null;
      AllowAllDevices: boolean;
      Devices: PluginDevice[] | null;
    };
    Mounts: PluginMount[] | null;
    Env: PluginEnv[] | null;
    Args: {
      Name: string;
      Description: string;
      Settable: string[] | null;
      Value: string[] | null;
    };
  };
}

export interface DiskUsageSummary {
  "@id"?: string;
  "@type"?: string;
  type: "images" | "containers" | "volumes" | "buildCache";
  count: number;
  active: number;
  totalSize: number;
  reclaimable: number;
}

export interface TargetStatus {
  targets: number;
  nodes: number;
}

export interface MonitoringStatus {
  prometheusConfigured: boolean;
  prometheusReachable: boolean;
  /**
   * Whether this caller may query the Prometheus proxy at all.
   */
  queryable: boolean;
  error?: string | undefined;
  nodeExporter: TargetStatus | null;
  cadvisor: TargetStatus | null;
}

export interface Identity {
  subject: string;
  displayName: string;
  email?: string | undefined;
  groups?: string[] | undefined;
  provider: string;
  raw?: Record<string, unknown> | undefined;
  permissions?: Record<string, string[]> | undefined;
}

export interface ClusterCapacity {
  maxNodeCPU: number;
  maxNodeMemory: number;
  totalCPU: number;
  totalMemory: number;
  nodeCount: number;
}

export interface PatchOp {
  op: string;
  path: string;
  value?: string | undefined;
}

/** One series of a Prometheus `vector` or `matrix` result. */
export interface PrometheusSeries {
  /** Absent on `scalar` and `string` results, which carry no labels. */
  metric?: Record<string, string> | undefined;
  /** Present on `vector` results (a single sample). */
  value?: [number, string] | undefined;
  /** Present on `matrix` results (a sample list). */
  values?: [number, string][] | undefined;
}

/**
 * The Prometheus HTTP API envelope, proxied verbatim through `/metrics`.
 *
 * `data` is absent when Prometheus answers with an error envelope
 * (`{"status":"error","errorType":...,"error":...}`).
 */
export interface PrometheusResponse {
  status?: "success" | "error" | undefined;
  errorType?: string | undefined;
  error?: string | undefined;
  data?: {
    resultType: "vector" | "matrix" | "scalar" | "string";
    result: PrometheusSeries[];
  };
}

type TaskTemplate = NonNullable<Service["Spec"]["TaskTemplate"]>;

export type Healthcheck = NonNullable<NonNullable<TaskTemplate["ContainerSpec"]>["Healthcheck"]>;

export type Placement = NonNullable<TaskTemplate["Placement"]>;
export type PortConfig = NonNullable<
  NonNullable<NonNullable<Service["Spec"]["EndpointSpec"]>["Ports"]>[number]
>;
export type UpdateConfig = NonNullable<Service["Spec"]["UpdateConfig"]>;
export type LogDriver = NonNullable<TaskTemplate["LogDriver"]>;
export type RestartPolicy = NonNullable<TaskTemplate["RestartPolicy"]>;

export interface ContainerConfig {
  command?: string[] | null | undefined;
  args?: string[] | null | undefined;
  dir: string;
  user: string;
  hostname: string;
  init?: boolean | null | undefined;
  tty: boolean;
  readOnly: boolean;
  stopSignal: string;
  stopGracePeriod?: number | null | undefined;
  capabilityAdd?: string[] | null | undefined;
  capabilityDrop?: string[] | null | undefined;
  groups?: string[] | null | undefined;
  hosts?: string[] | null | undefined;
  dnsConfig?:
    | {
        nameservers?: string[] | null | undefined;
        search?: string[] | null | undefined;
        options?: string[] | null | undefined;
      }
    | null
    | undefined;
}

export interface ServiceConfigRef {
  configID: string;
  configName: string;
  fileName: string;
}

/** A node-advertised resource such as a GPU; Docker sets exactly one of the two specs. */
export interface GenericResource {
  NamedResourceSpec?: { Kind?: string; Value?: string } | undefined;
  DiscreteResourceSpec?: { Kind?: string; Value?: number } | undefined;
}

export interface ServiceSecretRef {
  secretID: string;
  secretName: string;
  fileName: string;
}

export interface ServiceNetworkRef {
  target: string;
  aliases?: string[] | undefined;
}

export interface ServiceMount {
  Type?: string | undefined;
  Source?: string | undefined;
  Target?: string | undefined;
  ReadOnly?: boolean | undefined;
  BindOptions?: {
    Propagation?: string | undefined;
    NonRecursive?: boolean | undefined;
    CreateMountpoint?: boolean | undefined;
  };
  VolumeOptions?: {
    NoCopy?: boolean | undefined;
    Labels?: Record<string, string> | undefined;
    Subpath?: string | undefined;
  };
  TmpfsOptions?: {
    SizeBytes?: number | undefined;
    Mode?: number | undefined;
  };
  ImageOptions?: {
    Subpath?: string | undefined;
  };
  ClusterOptions?: Record<string, unknown> | undefined;
}

export type RecommendationCategory =
  | "over-provisioned"
  | "approaching-limit"
  | "at-limit"
  | "no-limits"
  | "no-reservations"
  | "no-healthcheck"
  | "no-restart-policy"
  | "newer-image"
  | "unused-version"
  | "flaky-service"
  | "node-disk-full"
  | "node-memory-pressure"
  | "single-replica"
  | "manager-has-workloads"
  | "uneven-distribution"
  | "single-manager"
  | "even-managers"
  | "quorum-at-risk"
  | "network-addresses-low";

export type RecommendationSeverity = "info" | "warning" | "critical";
export type RecommendationScope = "service" | "node" | "network" | "cluster" | "secret" | "config";

export interface Recommendation {
  category: RecommendationCategory;
  severity: RecommendationSeverity;
  scope: RecommendationScope;
  targetId: string;
  targetName: string;
  resource: string;
  message: string;
  current?: number | undefined;
  configured?: number | undefined;
  suggested?: number | undefined;
  fixAction?: string | undefined;
}

export interface RecommendationSummary {
  critical: number;
  warning: number;
  info: number;
}

export interface RecommendationsResponse {
  items: Recommendation[];
  total: number;
  summary: RecommendationSummary;
  computedAt: string;
}

export interface JGFDocument {
  graphs: JGFGraph[];
}

export interface JGFGraph {
  id: string;
  type: string;
  label: string;
  directed: boolean;
  metadata: JGFMetadata;
  nodes: Record<string, JGFNode>;
  edges?: JGFEdge[] | undefined;
  hyperedges?: JGFHyperedge[] | undefined;
}

export type JGFMetadata = Record<string, unknown> & { "@context": string };

export interface JGFNode {
  label: string;
  metadata: JGFMetadata;
}

export interface JGFEdge {
  source: string;
  target: string;
  metadata: JGFMetadata;
}

export interface JGFHyperedge {
  nodes: string[];
  metadata: JGFMetadata;
}

export interface LicenseEntry {
  id?: string | undefined;
  name?: string | undefined;
  url?: string | undefined;
}

export interface LicenseComponent {
  name: string;
  version?: string | undefined;
  description?: string | undefined;
  ecosystem: string;
  licenses: LicenseEntry[];
  homepage?: string | undefined;
  repository?: string | undefined;
  textId?: string | undefined;
  noticeId?: string | undefined;
}

export interface LicensesResponse {
  generatedAt?: string | undefined;
  components: LicenseComponent[];
}

export interface PublishedPort {
  Name?: string | undefined;
  Protocol: "tcp" | "udp" | "sctp";
  TargetPort: number;
  PublishedPort: number;
  PublishMode: "ingress" | "host";
  ServiceID: string;
  ServiceName: string;
  Stack?: string | undefined;
  Nodes?: string[] | undefined;
}

/**
 * What an image's attestations say about how it was built. Nothing in it is
 * verified: it is what the image claims about itself.
 */
export type AttestationStatus =
  | "available"
  | "none"
  | "unpinned"
  | "private"
  | "missing"
  | "unavailable"
  | "disabled";

export interface ImageProvenance {
  image: string;
  status: AttestationStatus;
  retryAfter?: string | undefined;
  platforms?: PlatformProvenance[] | undefined;
}

export interface PlatformProvenance {
  platform: string;
  manifestDigest: string;
  runningTasks: number;
  provenance?: ProvenanceSummary | undefined;
  /** Why provenance the image lists for this platform could not be read. */
  provenanceStatus?: "private" | "missing" | "unavailable" | undefined;
  sbom?: { digest: string; size: number; tooLarge: boolean } | undefined;
  dockerfile: boolean;
}

export interface ProvenanceSummary {
  source?: ProvenanceSource | undefined;
  dockerfilePath?: string | undefined;
  builder?: { value: string; href?: string | undefined } | undefined;
  startedOn?: string | undefined;
  finishedOn?: string | undefined;
  frontend?: string | undefined;
  reproducible?: boolean | undefined;
  inputs?: ProvenanceInput[] | undefined;
  ci?: ProvenanceCI | undefined;
}

export interface ProvenanceSource {
  repository: string;
  ref?: string | undefined;
  commit?: string | undefined;
  subdirectory?: string | undefined;
  repositoryUrl?: string | undefined;
  commitUrl?: string | undefined;
}

export interface ProvenanceInput {
  uri: string;
  digest?: string | undefined;
  image?: string | undefined;
}

export interface ProvenanceCI {
  actor?: string | undefined;
  triggeringActor?: string | undefined;
  event?: string | undefined;
  ref?: string | undefined;
  workflow?: string | undefined;
  workflowSha?: string | undefined;
  runId?: string | undefined;
  runAttempt?: string | undefined;
  runnerEnvironment?: string | undefined;
  runUrl?: string | undefined;
  workflowUrl?: string | undefined;
}

export interface SBOMPackage {
  name: string;
  version: string;
  ecosystem: string;
  license: string;
  purl: string;
  foundIn: string;
}

export interface ImageSBOM {
  platform: string;
  generators: string[] | null;
  created?: string | undefined;
  summary: { total: number; licensed: number; ecosystems: Record<string, number> | null };
  packages: SBOMPackage[];
}

export interface LayerDescriptor {
  digest: string;
  size: number;
}

export interface DockerfileStep {
  ranges: [number, number][];
  base: boolean;
  layers: LayerDescriptor[] | null;
}

export interface ImageDockerfile {
  platform: string;
  path: string;
  lines: string[];
  steps: DockerfileStep[] | null;
  unattributed: LayerDescriptor[] | null;
  totalSize: number;
  baseSize: number;
}
