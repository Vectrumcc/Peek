import { Link } from 'react-router'
import { EmptyState } from '@/components/empty-state'
import { buttonVariants } from '@/components/ui/button'
import { useTitle } from '@/hooks/use-title'

export default function NotFoundPage() {
  useTitle('Page not found')
  return (
    <div className="grid min-h-svh place-items-center p-4">
      <div className="w-full max-w-md">
        <EmptyState
          title="Page not found"
          description="This address doesn't match anything in the console."
          action={<Link to="/" className={buttonVariants({ variant: 'outline' })}>Back to dashboard</Link>}
        />
      </div>
    </div>
  )
}
