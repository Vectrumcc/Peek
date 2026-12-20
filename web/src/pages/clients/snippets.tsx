import { useQuery } from '@tanstack/react-query'
import { CodeBlock } from '@/components/code-block'
import { Skeleton } from '@/components/ui/skeleton'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { api } from '@/lib/api'
import type { ClientSnippets, SnippetKey } from '@/lib/types'

const TABS: { key: SnippetKey; label: string; hint: string }[] = [
  { key: 'claude-code', label: 'Claude Code', hint: 'Run in a terminal.' },
  { key: 'codex', label: 'Codex', hint: 'Add to ~/.codex/config.toml.' },
  { key: 'opencode', label: 'OpenCode', hint: 'Merge into opencode.json.' },
  { key: 'generic', label: 'Generic', hint: 'For any client that supports streamable HTTP with a bearer header.' },
]

/** Copy-paste configs for a client. Without `token` the snippets carry the <TOKEN> placeholder. */
export function SnippetTabs({ clientId, token }: { clientId: string; token?: string }) {
  const q = useQuery({
    // Always fetch the placeholder version; the token is substituted here and never sent in a URL or cached.
    queryKey: ['client', clientId, 'snippets'],
    queryFn: () => api.get<ClientSnippets>(`/api/clients/${clientId}/snippets`),
    staleTime: Infinity,
  })
  if (q.isPending) return <Skeleton className="h-32 w-full" />
  if (q.isError) return <p className="text-sm text-destructive">Couldn't load snippets: {q.error.message}</p>
  return (
    <Tabs defaultValue="claude-code">
      <TabsList>
        {TABS.map((t) => (
          <TabsTrigger key={t.key} value={t.key}>{t.label}</TabsTrigger>
        ))}
      </TabsList>
      {TABS.map((t) => (
        <TabsContent key={t.key} value={t.key} className="space-y-2">
          <p className="text-xs text-muted-foreground">{t.hint}</p>
          <CodeBlock code={token ? q.data.snippets[t.key].replaceAll('<TOKEN>', token) : q.data.snippets[t.key]} />
        </TabsContent>
      ))}
    </Tabs>
  )
}
