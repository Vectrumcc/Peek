import { useQueryClient } from '@tanstack/react-query'
import { Navigate, useNavigate } from 'react-router'
import { CredentialsForm } from '@/components/credentials-form'
import { useTitle } from '@/hooks/use-title'
import { api } from '@/lib/api'
import { useSetupStatus } from '@/lib/auth'

export default function SetupPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const setup = useSetupStatus()
  useTitle('Set up')

  if (setup.isPending) return null
  if (setup.data && !setup.data.needsSetup) return <Navigate to="/login" replace />

  return (
    <>
      <h1 className="mb-1 text-xl font-semibold tracking-tight">Create the owner account</h1>
      <p className="mb-5 text-sm text-muted-foreground">This hub has a single owner. Setup closes once the account exists.</p>
      <CredentialsForm
        submitLabel="Create account"
        newPassword
        setupCode
        onSubmit={async (username, password, setupCode) => {
          await api.post('/api/setup', { username, password, setupCode })
          qc.setQueryData(['setup-status'], { needsSetup: false, codeRequired: true })
          await qc.invalidateQueries({ queryKey: ['me'] })
          navigate('/', { replace: true })
        }}
      />
    </>
  )
}
