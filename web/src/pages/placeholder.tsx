import { ConstructionIcon } from 'lucide-react'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'

/** Stand-in for pages that later tasks fill in. */
export function PlaceholderPage({ title, description }: { title: string; description: string }) {
  return (
    <>
      <PageHeader title={title} description={description} />
      <EmptyState icon={ConstructionIcon} title="Coming soon" description="This page isn't built yet." />
    </>
  )
}
