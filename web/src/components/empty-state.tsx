import type { LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'

/** Dashed-border placeholder: says what is missing and offers the next action. */
export function EmptyState({ icon: Icon, title, description, action }: { icon?: LucideIcon; title: string; description?: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex flex-col items-center justify-center rounded-lg border border-dashed px-6 py-14 text-center">
      {Icon && <Icon className="mb-3 size-5 text-muted-foreground" aria-hidden />}
      <p className="text-sm font-medium">{title}</p>
      {description && <p className="mt-1 max-w-sm text-sm text-muted-foreground">{description}</p>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  )
}
