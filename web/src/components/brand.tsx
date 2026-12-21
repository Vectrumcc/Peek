import { cn } from '@/lib/utils'

export const APP_NAME = 'Peek'

/** The Peek app icon with the product name. */
export function Brand({ size = 'sm', className }: { size?: 'sm' | 'lg'; className?: string }) {
  return (
    <div className={cn('flex items-center', size === 'lg' ? 'gap-2.5' : 'gap-2', className)}>
      <img src="/peek.svg" alt="" aria-hidden className={cn('shrink-0 drop-shadow-sm', size === 'lg' ? 'size-8' : 'size-7')} />
      <span className={cn('font-semibold tracking-tight', size === 'lg' && 'text-lg')}>{APP_NAME}</span>
    </div>
  )
}
