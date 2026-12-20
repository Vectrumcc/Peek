import { createBrowserRouter, Navigate, useLocation } from 'react-router'
import { AppLayout, CenteredLayout, RequireAuth } from '@/components/layouts'
import ActivatePage from '@/pages/activate'
import ActivityPage from '@/pages/activity'
import AiProxyPage from '@/pages/ai'
import ClientDetailPage from '@/pages/clients/detail'
import ClientsListPage from '@/pages/clients/list'
import DashboardPage from '@/pages/dashboard'
import DeviceDetailPage from '@/pages/devices/detail'
import DevicesListPage from '@/pages/devices/list'
import LoginPage from '@/pages/login'
import McpDetailPage from '@/pages/mcp/detail'
import McpListPage from '@/pages/mcp/list'
import NotFoundPage from '@/pages/not-found'
import ProfileDetailPage from '@/pages/profiles/detail'
import ProfilesListPage from '@/pages/profiles/list'
import SettingsPage from '@/pages/settings'
import SkillDetailPage from '@/pages/skills/detail'
import SkillsListPage from '@/pages/skills/list'
import SetupPage from '@/pages/setup'

function DeviceRedirect() {
  return <Navigate to={`/activate${useLocation().search}`} replace />
}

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
          // Older hubs pointed the device-code response at /device; keep it working.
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
          { path: '/', element: <DashboardPage /> },
          { path: '/devices', element: <DevicesListPage /> },
          { path: '/devices/:id', element: <DeviceDetailPage /> },
          { path: '/skills', element: <SkillsListPage /> },
          { path: '/skills/:id', element: <SkillDetailPage /> },
          { path: '/mcp-servers', element: <McpListPage /> },
          { path: '/mcp-servers/:id', element: <McpDetailPage /> },
          { path: '/clients', element: <ClientsListPage /> },
          { path: '/clients/:id', element: <ClientDetailPage /> },
          { path: '/profiles', element: <ProfilesListPage /> },
          { path: '/profiles/:id', element: <ProfileDetailPage /> },
          { path: '/ai', element: <AiProxyPage /> },
          { path: '/activity', element: <ActivityPage /> },
          { path: '/settings', element: <SettingsPage /> },
        ],
      },
    ],
  },
  { path: '*', element: <NotFoundPage /> },
])
