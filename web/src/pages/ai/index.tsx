import { useSearchParams } from 'react-router'
import { PageHeader } from '@/components/page-header'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import AccountsTab from './accounts'
import KeysTab, { useHubUrl } from './keys'
import ModelsTab from './models'
import ProviderKeysTab from './provider-keys'
import { StatusBanner } from './status-banner'
import UsageTab from './usage'

const TABS = ['accounts', 'api-keys', 'models', 'keys', 'usage'] as const

export default function AiProxyPage() {
  const [params, setParams] = useSearchParams()
  const raw = params.get('tab') ?? 'accounts'
  const tab = (TABS as readonly string[]).includes(raw) ? raw : 'accounts'
  const hub = useHubUrl()
  return (
    <>
      <PageHeader
        title="AI proxy"
        description={`Sign in your Claude, ChatGPT/Codex and Antigravity accounts or add provider API keys. Devices reach them through ${hub}/v1 with their own key.`}
      />
      <StatusBanner />
      <Tabs value={tab} onValueChange={(t) => setParams(t === 'accounts' ? {} : { tab: t }, { replace: true })}>
        <TabsList>
          <TabsTrigger value="accounts">Accounts</TabsTrigger>
          <TabsTrigger value="api-keys">Provider keys</TabsTrigger>
          <TabsTrigger value="models">Models</TabsTrigger>
          <TabsTrigger value="keys">Peek keys</TabsTrigger>
          <TabsTrigger value="usage">Usage</TabsTrigger>
        </TabsList>
        <TabsContent value="accounts" className="mt-4"><AccountsTab /></TabsContent>
        <TabsContent value="api-keys" className="mt-4"><ProviderKeysTab /></TabsContent>
        <TabsContent value="models" className="mt-4"><ModelsTab /></TabsContent>
        <TabsContent value="keys" className="mt-4"><KeysTab /></TabsContent>
        <TabsContent value="usage" className="mt-4"><UsageTab /></TabsContent>
      </Tabs>
    </>
  )
}
