// Wire types derived from the Go server JSON (internal/server/**). camelCase.

export interface User {
  id: string
  username: string
}

export interface SetupStatus {
  needsSetup: boolean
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
    providers: number
  }
  recentSyncs: { deviceId: string; name: string; lastSyncAt: number; ok: boolean }[]
  syncErrors: { deviceId: string; name: string; lastSyncAt: number; message: string }[]
  usage7d: { day: string; requests: number; cost: number }[]
  checklist: { mcp: boolean; skill: boolean; device: boolean }
  installCommand: string
}

export interface ItemResult {
  harness: Harness
  kind: 'skill' | 'mcp' | 'aiproxy'
  name: string
  action: 'installed' | 'updated' | 'removed' | 'unchanged' | 'skipped' | 'conflict' | 'error'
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
  gitUrl: string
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
