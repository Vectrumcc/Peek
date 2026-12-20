import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LayersIcon, PlusIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { Profile } from '@/lib/types'

function CreateDialog({ open, setOpen }: { open: boolean; setOpen: (o: boolean) => void }) {
  const [name, setName] = useState('')
  const qc = useQueryClient()
  const create = useMutation({
    mutationFn: () => api.post<Profile>('/api/profiles', { name: name.trim() }),
    onSuccess: (p) => {
      qc.invalidateQueries({ queryKey: ['profiles'] })
      toast.success(`Created profile ${p.name}`)
      setName('')
      setOpen(false)
    },
    onError: (e) => toast.error(`Couldn't create profile: ${e.message}`),
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (name.trim()) create.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Create profile</DialogTitle>
          <DialogDescription>A profile is a reusable set of skills and MCP servers. Devices that use it inherit everything it includes.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4">
          <div className="space-y-1.5">
            <Label htmlFor="profile-name">Name</Label>
            <Input id="profile-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="Backend work" maxLength={100} autoFocus />
          </div>
          {create.isError && <p role="alert" className="text-sm text-destructive">Couldn't create profile: {create.error.message}</p>}
          <Button type="submit" disabled={!name.trim() || create.isPending}>{create.isPending ? 'Creating...' : 'Create profile'}</Button>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export default function ProfilesListPage() {
  const profiles = useQuery({ queryKey: ['profiles'], queryFn: () => api.get<Profile[]>('/api/profiles') })
  const [creating, setCreating] = useState(false)
  const add = <Button size="sm" onClick={() => setCreating(true)}><PlusIcon /> Create profile</Button>
  return (
    <>
      <CreateDialog open={creating} setOpen={setCreating} />
      <PageHeader title="Profiles" description="Reusable sets of skills and MCP servers that devices can share." actions={profiles.data?.length ? add : undefined} />
      {profiles.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : profiles.isError ? (
        <EmptyState title="Couldn't load profiles" description={profiles.error.message} action={<Button variant="outline" size="sm" onClick={() => profiles.refetch()}>Try again</Button>} />
      ) : profiles.data.length === 0 ? (
        <EmptyState icon={LayersIcon} title="No profiles yet" description="Create one to assign skills and MCP servers to several devices at once." action={add} />
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Profile</TableHead>
                <TableHead>Devices</TableHead>
                <TableHead>Created</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {profiles.data.map((p) => (
                <TableRow key={p.id}>
                  <TableCell><Link to={`/profiles/${p.id}`} className="font-medium hover:underline">{p.name}</Link></TableCell>
                  <TableCell className="text-sm">{p.deviceCount}</TableCell>
                  <TableCell className="text-sm text-muted-foreground">{timeAgo(p.createdAt)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </>
  )
}
