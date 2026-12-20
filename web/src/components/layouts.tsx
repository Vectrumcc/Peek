import { Loader2Icon } from 'lucide-react'
import { Navigate, Outlet, useLocation } from 'react-router'
import { AppSidebar } from '@/components/app-sidebar'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'
import { useMe, useSetupStatus } from '@/lib/auth'

function Splash() {
  return (
    <div className="grid min-h-svh place-items-center text-muted-foreground">
      <Loader2Icon className="size-5 animate-spin" aria-label="Loading" />
    </div>
  )
}

/** Redirects to /setup or /login (with ?next=) until a session exists; otherwise renders children routes. */
export function RequireAuth() {
  const loc = useLocation()
  const setup = useSetupStatus()
  const me = useMe()
  if (setup.isPending || me.isPending) return <Splash />
  if (setup.data?.needsSetup) return <Navigate to="/setup" replace />
  if (!me.data) {
    const next = loc.pathname + loc.search
    return <Navigate to={next === '/' ? '/login' : `/login?next=${encodeURIComponent(next)}`} replace />
  }
  return <Outlet />
}

/** Sidebar shell for the main console pages. */
export function AppLayout() {
  return (
    <SidebarProvider>
      <AppSidebar />
      <SidebarInset>
        <div className="flex h-12 items-center border-b px-3 md:hidden">
          <SidebarTrigger />
        </div>
        <main className="mx-auto w-full max-w-6xl flex-1 p-4 md:p-8">
          <Outlet />
        </main>
      </SidebarInset>
    </SidebarProvider>
  )
}

/** Centered, chromeless shell for setup, login and activation. */
export function CenteredLayout() {
  return (
    <div className="grid min-h-svh place-items-center p-4">
      <div className="w-full max-w-sm">
        <div className="mb-6 flex items-center gap-2">
          <span className="grid size-7 place-items-center rounded-md bg-primary font-mono text-xs font-semibold text-primary-foreground">ah</span>
          <span className="text-lg font-semibold tracking-tight">ai-head</span>
        </div>
        <Outlet />
      </div>
    </div>
  )
}
