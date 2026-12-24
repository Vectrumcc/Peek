// Wire types derived from the Go server JSON (internal/server/**). camelCase.

export interface User {
  id: string
  username: string
}

export interface SetupStatus {
  needsSetup: boolean
  codeRequired: boolean
}

export interface VersionInfo {
  version: string
}

export type Harness = 'claude-code' | 'codex' | 'opencode'
export const ALL_HARNESSES: Harness[] = ['claude-code', 'codex', 'opencode']

export interface Profile {
  id: string
  name: string
  createdAt: number
  deviceCount: number
}

export interface PendingDevice {
  userCode: string
  status: string
  hostname: string
  os: string
  arch: string
  harnesses: string[]
  expiresAt: number
  relinkDevice: { id: string; name: string } | null
  /** The device this code connected; "" until the CLI has picked up the approval. */
  deviceId: string
}

export interface ApproveRequest {
  userCode: string
  name: string
  profileId: string
}

export interface Dashboard {
  counts: {
    devices: number
    devicesOnline: number
    skills: number
    mcps: number
    clients: number
    aiAccounts: number
  }
  /** conflicts: items the device skipped because it has its own version. */
  recentSyncs: { deviceId: string; name: string; lastSyncAt: number; ok: boolean; conflicts: number }[]
  syncErrors: { deviceId: string; name: string; lastSyncAt: number; message: string }[]
  usage7d: { day: string; requests: number; cost: number }[]
  checklist: { mcp: boolean; skill: boolean; device: boolean; assigned: boolean }
  installCommand: string
}

export interface ItemResult {
  harness: Harness
  kind: 'skill' | 'mcp' | 'aiproxy'
  name: string
  action: 'installed' | 'updated' | 'adopted' | 'removed' | 'unchanged' | 'skipped' | 'conflict' | 'error'
  message: string
}

export interface SyncReport {
  revision: string
  ok: boolean
  harnesses: Harness[]
  cliVersion: string
  results: ItemResult[] | null
}

export interface Device {
  id: string
  name: string
  hostname: string
  os: string
  arch: string
  cliVersion: string
  harnesses: Harness[]
  profileId: string | null
  lastSeenAt: number | null
  lastSyncAt: number | null
  lastSyncOk: boolean | null
  lastReport: SyncReport | null
  online: boolean
}

export type ItemKind = 'skill' | 'mcp' | 'aiproxy'
export type Effect = 'include' | 'exclude' | 'inherit'

export interface MatrixCell {
  effective: boolean
  source: 'profile' | 'device' | 'none'
  effect: Effect
  pinHash?: string
  /** Device scope: the device's profile includes the item, so "inherit" means on. */
  inherited?: boolean
}

/** GET /api/assignments/{kind}/{id}: a profile or device with the state of one item. */
export interface AssignmentTarget {
  scope: 'device' | 'profile'
  id: string
  name: string
  /** Name of the device's profile, "" for none. */
  profile: string
  cells: Partial<Record<Harness, MatrixCell>>
}

export interface MatrixRow {
  itemKind: ItemKind
  itemId: string
  name: string
  cells: Partial<Record<Harness, MatrixCell>>
}

export interface Matrix {
  harnesses: Harness[]
  rows: MatrixRow[]
}

export interface AssignmentBody {
  harness: Harness
  itemKind: ItemKind
  itemId: string
  effect: Effect
  pinHash?: string
}

export type SkillSource = 'upload' | 'inline' | 'git'

export interface Skill {
  id: string
  name: string
  description: string
  sourceType: SkillSource
  /** Never contains credentials; see hasCredentials. */
  gitUrl: string
  /** Sealed git credentials are stored for the remote (private repo). */
  hasCredentials: boolean
  gitRef: string
  gitSubpath: string
  currentHash: string
  lastCheckedAt: number
  lastError: string
  updatedAt: number
  usedOn: number
}

export interface SkillFileInfo {
  path: string
  size: number
  mode: number
}

export interface GitSkillFound {
  path: string
  name: string
  description: string
}

/** POST /api/skills/git/resolve: a pasted `npx skills add` command, scanned. */
export interface GitResolveResult {
  url: string
  ref: string
  skills: GitSkillFound[] | null
  selected: string[]
  notes: string[] | null
  /** The command named its skills and all were found: import without asking. */
  auto: boolean
}

export interface GitImportResult {
  created: Skill[] | null
  skipped: { path: string; reason: string }[] | null
}

export interface SkillVersion {
  hash: string
  size: number
  createdAt: number
}

/** Subset of GET /api/mcp used by the assignment matrix. */
export interface McpSummary {
  id: string
  name: string
  mode: 'remote' | 'local'
  enabled: boolean
}

export type McpMode = 'remote' | 'local'
export type McpTransport = 'stdio' | 'http'
export type McpStatus = 'ok' | 'error' | 'unknown' | 'needs_reauth'
export type McpAuth = 'none' | 'headers' | 'oauth'

export interface McpOAuth {
  status: 'disconnected' | 'connected' | 'needs_reauth'
  clientId: string
  manualClient: boolean
  hasClientSecret: boolean
  scopes: string
  redirectUri: string
  /** Access token expiry, unix ms. */
  expiresAt: number | null
}

export interface McpTool {
  name: string
  description: string
}

/** Server JSON for an MCP server. env/headers values are masked ("••••") by the server. */
export interface McpServer {
  id: string
  name: string
  mode: McpMode
  transport: McpTransport
  command: string
  args: string[]
  env: Record<string, string>
  url: string
  headers: Record<string, string>
  auth: McpAuth
  oauth: McpOAuth | null
  enabled: boolean
  disabledTools: string[]
  /** Set when the stored disabled-tools list is unreadable. */
  toolsError: string
  tools: McpTool[]
  status: McpStatus
  lastError: string
  usedBy: { devices: number; clients: number }
  createdAt: number
  updatedAt: number
}

export interface McpBody {
  name: string
  mode: McpMode
  transport: McpTransport
  command: string
  args: string[]
  env: Record<string, string>
  url: string
  headers: Record<string, string>
  auth: McpAuth
  /** Owner-entered OAuth client; omit oauthClientId for an automatically registered one. */
  oauthClientId?: string
  /** Send the mask to keep a stored secret. */
  oauthClientSecret?: string
  oauthScopes?: string
  enabled?: boolean
}

/** POST /api/mcp/parse-command: a pasted install command read into form values (not saved). */
export interface McpParsed {
  draft: McpBody
  notes: string[]
}

export interface McpImportResult {
  created: McpServer[]
  skipped: { name: string; reason: string }[]
  renamed: { from: string; to: string }[]
}

export interface ClientServer {
  mcpId: string
  name: string
  disabledTools: string[]
}

export interface Client {
  id: string
  name: string
  createdAt: number
  lastUsedAt: number | null
  servers: ClientServer[]
  url: string
}

export type ClientCreated = Client & { token: string }

export type SnippetKey = 'claude-code' | 'codex' | 'opencode' | 'generic'

export interface ClientSnippets {
  url: string
  snippets: Record<SnippetKey, string>
}

export interface AccessEntry {
  mcpId: string
  disabledTools: string[]
}

export interface AiStatus {
  configured: boolean
  healthy: boolean
  error: string
  lastSync: number | null
  accounts: number
}

export type LoginProvider = 'claude' | 'codex' | 'antigravity'

export interface AiAccount {
  id: string
  provider: string
  label: string
  email: string
  status: string
  disabled: boolean
  needsSignIn: boolean
  expiresAt: number | null
}

export interface AiLoginStart {
  url: string
  state: string
}

export interface AiLoginStatus {
  status: 'ok' | 'wait' | 'error' | string
  error: string
}

export type KeyKind = 'claude' | 'codex' | 'gemini' | 'openai-compat'

/** name is the upstream model, alias what clients send. fork: the upstream name keeps working next to the alias; the server omits it when false and treats it as true when a PUT row lacks it. */
export interface ModelAlias {
  name: string
  alias: string
  fork?: boolean
}

/** keyMasked is the server's masked form; the full key is never returned. */
export interface AiProviderKey {
  id: string
  kind: KeyKind
  name: string
  baseUrl: string
  keyMasked: string
  models: ModelAlias[]
}

export interface AiProviderKeyBody {
  kind: KeyKind
  name: string
  baseUrl: string
  apiKey: string
  models: ModelAlias[]
}

/** Prices are USD per 1M tokens; price is null until set. */
export interface AiModel {
  id: string
  ownedBy: string
  price: { input: number; output: number } | null
}

/** GET /api/ai/prices: only models with a price that was set. */
export interface AiPrice {
  model: string
  input: number
  output: number
}

export type AiAliases = Record<string, ModelAlias[]>

export interface AiKey {
  id: string
  name: string
  deviceId: string
  deviceName: string
  prefix: string
  createdAt: number
  lastUsedAt: number | null
}

export interface AiKeyCreated {
  id: string
  name: string
  key: string
  createdAt: number
}

export interface UsageRow {
  key: string
  requests: number
  inputTokens: number
  outputTokens: number
  cost: number
  errors: number
  /** Set when every request in the row used the same provider. */
  provider: string
  cacheReadTokens: number
  cacheCreationTokens: number
}

export interface UsageResponse {
  rows: UsageRow[]
  totals: UsageRow
}

export interface ActivityEntry {
  id: string
  ts: number
  kind: string
  subject: string
  message: string
  meta: Record<string, unknown> | null
}

/** GET /api/activity: nextBefore is the cursor for the next page ("" on the last). */
export interface ActivityPage {
  items: ActivityEntry[]
  nextBefore: string
}

export interface Settings {
  publicUrl: string
  gitPollMinutes: number
  effectivePublicUrl: string
}
