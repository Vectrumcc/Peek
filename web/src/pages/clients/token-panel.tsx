import { TriangleAlertIcon } from 'lucide-react'
import { CopyField } from '@/components/code-block'
import { SnippetTabs } from './snippets'

/** Shows a freshly issued token once, with ready-to-paste snippets. */
export function TokenPanel({ clientId, token }: { clientId: string; token: string }) {
  return (
    <div className="space-y-4">
      <div className="flex gap-2 rounded-md border border-warning/40 bg-warning/10 p-3 text-sm">
        <TriangleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
        <p>Copy this token now. It is shown only once and cannot be retrieved later; if you lose it, rotate the token.</p>
      </div>
      <CopyField value={token} />
      <SnippetTabs clientId={clientId} token={token} />
    </div>
  )
}
