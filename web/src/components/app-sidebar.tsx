import {
  ActivityIcon,
  BotIcon,
  ChevronsUpDownIcon,
  KeyRoundIcon,
  LayersIcon,
  LayoutDashboardIcon,
  LogOutIcon,
  MonitorIcon,
  MoonIcon,
  PlugIcon,
  ServerIcon,
  SettingsIcon,
  SparklesIcon,
  SunIcon,
  type LucideIcon,
} from 'lucide-react'
import { Link, useLocation, useNavigate } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { useTheme, type Theme } from '@/components/theme'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from '@/components/ui/sidebar'
import { api } from '@/lib/api'
import { useMe, useVersion } from '@/lib/auth'

const items: { to: string; label: string; icon: LucideIcon; end?: boolean }[] = [
  { to: '/', label: 'Dashboard', icon: LayoutDashboardIcon, end: true },
  { to: '/devices', label: 'Devices', icon: ServerIcon },
  { to: '/skills', label: 'Skills', icon: SparklesIcon },
  { to: '/mcp-servers', label: 'MCP Servers', icon: PlugIcon },
  { to: '/clients', label: 'Clients', icon: KeyRoundIcon },
  { to: '/profiles', label: 'Profiles', icon: LayersIcon },
  { to: '/ai', label: 'AI Proxy', icon: BotIcon },
  { to: '/activity', label: 'Activity', icon: ActivityIcon },
  { to: '/settings', label: 'Settings', icon: SettingsIcon },
]

export function AppSidebar() {
  const me = useMe().data
  const version = useVersion().data?.version
  const { theme, setTheme } = useTheme()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { pathname } = useLocation()
  const { setOpenMobile } = useSidebar()

  async function logout() {
    try {
      await api.post('/api/auth/logout')
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Logout failed')
      return
    }
    qc.clear()
    navigate('/login')
  }

  return (
    <Sidebar>
      <SidebarHeader>
        <div className="flex items-center gap-2 px-2 py-1.5">
          <span className="grid size-6 place-items-center rounded-md bg-primary font-mono text-xs font-semibold text-primary-foreground">ah</span>
          <span className="font-semibold tracking-tight">ai-head</span>
        </div>
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupContent>
            <SidebarMenu>
              {items.map((it) => (
                <SidebarMenuItem key={it.to}>
                  <SidebarMenuButton asChild isActive={it.end ? pathname === it.to : pathname === it.to || pathname.startsWith(`${it.to}/`)}>
                    <Link to={it.to} onClick={() => setOpenMobile(false)}>
                      <it.icon />
                      <span>{it.label}</span>
                    </Link>
                  </SidebarMenuButton>
                </SidebarMenuItem>
              ))}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>
      <SidebarFooter>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <SidebarMenuButton size="lg" className="data-[state=open]:bg-sidebar-accent">
              <span className="grid size-8 place-items-center rounded-md bg-sidebar-accent font-mono text-xs uppercase">{me?.username.slice(0, 2)}</span>
              <span className="grid flex-1 text-left leading-tight">
                <span className="truncate text-sm font-medium">{me?.username}</span>
                <span className="truncate font-mono text-xs text-muted-foreground">{version ? `hub ${version}` : 'hub'}</span>
              </span>
              <ChevronsUpDownIcon className="ml-auto size-4" />
            </SidebarMenuButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent side="top" align="start" className="w-56">
            <DropdownMenuLabel>Theme</DropdownMenuLabel>
            <DropdownMenuRadioGroup value={theme} onValueChange={(v) => setTheme(v as Theme)}>
              <DropdownMenuRadioItem value="light"><SunIcon /> Light</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="dark"><MoonIcon /> Dark</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="system"><MonitorIcon /> System</DropdownMenuRadioItem>
            </DropdownMenuRadioGroup>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={logout}>
              <LogOutIcon /> Log out
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarFooter>
    </Sidebar>
  )
}
