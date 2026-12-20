import { useQuery } from '@tanstack/react-query'
import { BookOpenIcon, PlusIcon } from 'lucide-react'
import { Link } from 'react-router'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { Skill } from '@/lib/types'
import { AddSkillDialog } from './add-dialog'

export const SOURCE_LABEL = { upload: 'Upload', inline: 'Inline', git: 'Git' } as const

export default function SkillsListPage() {
  const skills = useQuery({ queryKey: ['skills'], queryFn: () => api.get<Skill[]>('/api/skills') })
  const add = (
    <AddSkillDialog trigger={<Button size="sm"><PlusIcon /> Add skill</Button>} />
  )
  return (
    <>
      <PageHeader title="Skills" description="Agent Skills distributed to your devices." actions={skills.data?.length ? add : undefined} />
      {skills.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : skills.isError ? (
        <EmptyState title="Couldn't load skills" description={skills.error.message} />
      ) : skills.data.length === 0 ? (
        <EmptyState icon={BookOpenIcon} title="No skills yet" description="Upload an archive, import from a git repository, or write one here." action={add} />
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Skill</TableHead>
                <TableHead>Source</TableHead>
                <TableHead>Used on</TableHead>
                <TableHead>Updated</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {skills.data.map((s) => (
                <TableRow key={s.id}>
                  <TableCell className="max-w-md">
                    <Link to={`/skills/${s.id}`} className="font-mono text-sm font-medium hover:underline">{s.name}</Link>
                    <div className="truncate text-xs text-muted-foreground">{s.description}</div>
                  </TableCell>
                  <TableCell><Badge variant="outline" className="font-normal">{SOURCE_LABEL[s.sourceType] ?? s.sourceType}</Badge></TableCell>
                  <TableCell className="text-sm">{s.usedOn === 0 ? <span className="text-muted-foreground">Unused</span> : `${s.usedOn} device${s.usedOn === 1 ? '' : 's'}`}</TableCell>
                  <TableCell className="text-sm text-muted-foreground">{timeAgo(s.updatedAt)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </>
  )
}
