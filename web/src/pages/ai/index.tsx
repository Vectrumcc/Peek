import { useSearchParams } from 'react-router'
import { PageHeader } from '@/components/page-header'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import KeysTab from './keys'
import ModelsTab from './models'
import ProvidersTab from './providers'
import UsageTab from './usage'

const TABS = ['providers', 'models', 'keys', 'usage'] as const

export default function AiProxyPage() {
  const [params, setParams] = useSearchParams()
  const raw = params.get('tab') ?? 'providers'
  const tab = (TABS as readonly string[]).includes(raw) ? raw : 'providers'
  return (
    <>
      <PageHeader title="AI proxy" description="One endpoint for Claude Code, Codex and OpenCode. The hub routes requests to your providers and records usage and cost." />
      <Tabs value={tab} onValueChange={(t) => setParams(t === 'providers' ? {} : { tab: t }, { replace: true })}>
        <TabsList>
          <TabsTrigger value="providers">Providers</TabsTrigger>
          <TabsTrigger value="models">Models</TabsTrigger>
          <TabsTrigger value="keys">Keys</TabsTrigger>
          <TabsTrigger value="usage">Usage</TabsTrigger>
        </TabsList>
        <TabsContent value="providers" className="mt-4"><ProvidersTab /></TabsContent>
        <TabsContent value="models" className="mt-4"><ModelsTab /></TabsContent>
        <TabsContent value="keys" className="mt-4"><KeysTab /></TabsContent>
        <TabsContent value="usage" className="mt-4"><UsageTab /></TabsContent>
      </Tabs>
    </>
  )
}
