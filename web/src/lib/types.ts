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
