import { useQueryClient } from '@tanstack/react-query'
import { Navigate, useNavigate, useSearchParams } from 'react-router'
import { CredentialsForm } from '@/components/credentials-form'
import { useTitle } from '@/hooks/use-title'
import { api } from '@/lib/api'
import { safeNext, useMe, useSetupStatus } from '@/lib/auth'

export default function LoginPage() {
  const [params] = useSearchParams()
  const next = safeNext(params.get('next'))
  const qc = useQueryClient()
  const navigate = useNavigate()
  const setup = useSetupStatus()
  const me = useMe()
  useTitle('Log in')

  if (setup.data?.needsSetup) return <Navigate to="/setup" replace />
  if (me.data) return <Navigate to={next} replace />

  return (
    <>
      <h1 className="mb-1 text-xl font-semibold tracking-tight">Log in</h1>
      <p className="mb-5 text-sm text-muted-foreground">Sign in to manage your devices, skills and MCP servers.</p>
      <CredentialsForm
        submitLabel="Log in"
        onSubmit={async (username, password) => {
          await api.post('/api/auth/login', { username, password })
          await qc.invalidateQueries({ queryKey: ['me'] })
          navigate(next, { replace: true })
        }}
      />
    </>
  )
}
