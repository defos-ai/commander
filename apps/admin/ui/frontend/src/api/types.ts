export interface Mission {
  name: string;
  objectives: string[];
  required_actions: string[] | null;
  optional_actions?: string[];
  action_definitions?: ActionDefinition[];
  starting_actions: string[] | null;
  policies?: MissionPolicies | null;
  input_schema: Record<string, unknown> | null;
  output_schema: Record<string, unknown> | null;
}

export interface MissionPolicies {
  continuation?: ContinuationPolicy | null;
  completion?: CompletionPolicy | null;
  sharing?: SharingRoute[] | null;
}

export interface ContinuationPolicy {
  aggregate_results?: string[] | null;
  model_review?: string[] | null;
}

export interface CompletionPolicy {
  decision_by: 'model' | 'operator';
}

export interface SharingRoute {
  from_actions: string[];
  to_actions: string[];
  include: ('results' | 'artifacts' | 'decisions')[];
}

export interface ActionDefinition {
  name: string;
  description: string;
  required_secrets?: string[];
  input_schema: Record<string, unknown>;
  output_schema: Record<string, unknown>;
}

export interface Action extends Omit<ActionDefinition, 'input_schema' | 'output_schema'> {
  status: string;
  status_reason?: string;
  missing_requirements?: ActionRequirement[] | null;
  input_schema: Record<string, unknown> | null;
  output_schema: Record<string, unknown> | null;
}

export interface ActionRequirement {
  kind: string;
  name: string;
  // Sensitivity of local configuration; managed secrets use kind: 'secret'.
  sensitive?: boolean;
}

export interface AgentDependency {
  name: string;
  description: string;
  version?: string;
}

export interface TaskSelector {
  hostname: string;
}

export interface StopSelector {
  /** Any of these agent IDs (1-100, unique); a single agent is a one-entry list. */
  ids?: string[];
  /** Agents must declare every listed tag. */
  tags?: string[];
  type?: string;
  version?: string;
  hostname?: string;
}

export interface Agent {
  id: string;
  type: string;
  version?: string;
  status: string;
  work?: AgentWork | null;
  stop_command_id?: string;
  stop_requested_at?: string;
  server: { ip_address: string; hostname: string };
  responsibilities: string[] | null;
  /** Groups the agent declares, such as "validation". */
  tags?: string[];
  /** Outbound messages the agent may send, such as "service.observed/v1". */
  message_types?: string[];
  dependencies?: AgentDependency[];
  actions: Action[] | null;
  discovery_scope: { paths: string[] | null; services: string[] | null } | null;
  config: unknown;
  observed_at?: string;
  last_seen: string;
  last_heartbeat: string;
  lease_expires_at?: string;
  stale: boolean;
}

export interface AgentWork {
  operation_id?: string;
  task_id?: string;
  action_name: string;
  command_id?: string;
  missing_requirements?: ActionRequirement[] | null;
}

export interface Controller {
  id: string;
  type: string;
  status: string;
  status_reason?: string;
  server: { hostname: string; os: string; arch: string };
  version: string;
  agent_selector: string;
  started_at: string;
  last_heartbeat: string;
  lease_expires_at: string;
  stale: boolean;
}
