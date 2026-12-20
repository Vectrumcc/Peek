import { useQuery } from '@tanstack/react-query'
import { api, ApiError } from '@/lib/api'
import type { SetupStatus, User, VersionInfo } from '@/lib/types'

export const setupStatusQuery = { queryKey: ['setup-status'], queryFn: () => api.get<SetupStatus>('/api/setup/status'), staleTime: 30_000 }

export const meQuery = {
  queryKey: ['me'],
  queryFn: async (): Promise<User | null> => {
    try {
      return await api.get<User>('/api/auth/me')
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) return null
      throw e
    }
  },
  staleTime: 60_000,
  retry: false,
}

export const useSetupStatus = () => useQuery(setupStatusQuery)
export const useMe = () => useQuery(meQuery)
export const useVersion = () =>
  useQuery({ queryKey: ['version'], queryFn: () => api.get<VersionInfo>('/api/version'), staleTime: Infinity })

/** Only follow same-origin relative paths from ?next=. */
export function safeNext(next: string | null): string {
  return next && next.startsWith('/') && !next.startsWith('//') ? next : '/'
}
