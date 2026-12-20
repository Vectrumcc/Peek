import { createBrowserRouter, Navigate, useLocation } from 'react-router'
import { AppLayout, CenteredLayout, RequireAuth } from '@/components/layouts'
import ActivatePage from '@/pages/activate'
import DeviceDetailPage from '@/pages/devices/detail'
import DevicesListPage from '@/pages/devices/list'
import LoginPage from '@/pages/login'
import NotFoundPage from '@/pages/not-found'
import { PlaceholderPage } from '@/pages/placeholder'
import SkillDetailPage from '@/pages/skills/detail'
import SkillsListPage from '@/pages/skills/list'
import SetupPage from '@/pages/setup'

function DeviceRedirect() {
  return <Navigate to={`/activate${useLocation().search}`} replace />
}

const ph = (title: string, description: string) => <PlaceholderPage title={title} description={description} />

export const router = createBrowserRouter([
  {
    element: <CenteredLayout />,
    children: [
      { path: '/setup', element: <SetupPage /> },
      { path: '/login', element: <LoginPage /> },
      {
        element: <RequireAuth />,
        children: [
          { path: '/activate', element: <ActivatePage /> },
          // The server's device-code response points at /device; keep it working.
          { path: '/device', element: <DeviceRedirect /> },
        ],
      },
    ],
  },
  {
    element: <RequireAuth />,
    children: [
      {
        element: <AppLayout />,
        children: [
          { path: '/', element: ph('Dashboard', 'Fleet health and recent activity.') },
          { path: '/devices', element: <DevicesListPage /> },
          { path: '/devices/:id', element: <DeviceDetailPage /> },
          { path: '/skills', element: <SkillsListPage /> },
          { path: '/skills/:id', element: <SkillDetailPage /> },
          { path: '/mcp', element: ph('MCP Servers', 'Upstream servers exposed locally or through the gateway.') },
          { path: '/clients', element: ph('Clients', 'Tokens for tools that connect to the gateway.') },
          { path: '/profiles', element: ph('Profiles', 'Reusable sets of skills and MCP servers.') },
          { path: '/ai', element: ph('AI Proxy', 'Providers, models and keys behind the AI proxy.') },
          { path: '/activity', element: ph('Activity', 'Recent changes and sync events.') },
          { path: '/settings', element: ph('Settings', 'Hub and account settings.') },
        ],
      },
    ],
  },
  { path: '*', element: <NotFoundPage /> },
])
