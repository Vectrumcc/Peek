# peek web design notes

Direction: a calm, dense, keyboard-friendly ops console (Linear / Vercel dashboard). Neutral cool-grey base, ONE accent
(ink-violet), monospace for anything copy-pasteable. Light and dark are both first-class; default follows the system.

## Tokens (src/index.css, shadcn CSS variables, oklch)

| Token | Light | Dark | Use |
|---|---|---|---|
| `--background` | 0.992 0.002 270 | 0.16 0.008 270 | page |
| `--card` / `--popover` | white | 0.2 0.01 270 | surfaces |
| `--foreground` | 0.2 0.01 270 | 0.96 0.003 270 | text |
| `--muted-foreground` | 0.556 0 0 | 0.708 0 0 | secondary text |
| `--border` | 0.922 0 0 | white 10% | hairlines |
| `--primary` (the accent) | 0.52 0.22 275 | 0.68 0.17 275 | primary buttons, active nav, focus ring (`--ring`) |
| `--success` / `--warning` / `--destructive` | green / amber / red | brighter | status only, never decoration |
| `--subtle` | grey | grey | idle status dot |

Rules: the accent appears on primary actions, the logo mark and focus rings only. Do not introduce a second hue. Status
colours (`text-success`, `bg-warning`, ...) mean state, nothing else. Tailwind utilities: `bg-primary`, `text-success`, etc.

## Typography

- Sans: Geist Variable (`font-sans`). Mono: Geist Mono Variable (`font-mono`).
- Page title `text-xl font-semibold tracking-tight`; body `text-sm`; helper text `text-xs text-muted-foreground`.
- Use `font-mono` for tokens, IDs, user codes, hostnames, commands, paths, versions. Sentence case everywhere; no ALL-CAPS labels.

## Spacing and layout

- Radius `--radius: 0.5rem`. Borders over shadows; no card shadows, no gradients.
- Main content: `max-w-6xl`, `p-4 md:p-8`. Page header margin-bottom 1.5rem. Forms: `space-y-4`, label + control `space-y-1.5`.
- Centered auth/activate pages: `CenteredLayout`, `max-w-sm`.

## Components (src/components)

- `PageHeader` - every page starts with it: title, optional right-aligned actions, and a description only when it says
  something the title doesn't.
- `EmptyState` - dashed border box: icon, what is missing, one sentence, one action. Placeholder pages use title "Coming soon".
- `CodeBlock` (multi-line) / `CopyField` (single value) - monospace with a copy button (works without a secure context).
  Use for install commands, tokens, config snippets. Show secrets once with a `CopyField`.
- `StatusDot` - 8px dot (`ok|warn|error|idle`) plus a text label; colour is never the only signal.
- `ConfirmDialog` - wraps shadcn AlertDialog; destructive actions only (delete, revoke, rotate). The trigger is passed in.
- Toasts via `sonner` (`toast.success('Saved')`); reuse the action verb from the button. Errors state what failed.

## Leave out

- Count tiles, charts without axes, and anything already said elsewhere on the page.
- Pills around plain words (`Badge` is for a state that stands out), decorative icons, cards inside cards, blurred overlays.
- Hashes, byte sizes, raw keys and rows that say nothing happened.

## Conventions

- API access only through `src/lib/api.ts` (adds the CSRF header, throws `ApiError`). Server data via TanStack Query.
- Types in `src/lib/types.ts` mirror the Go JSON; add yours there per task.
- Auth: `RequireAuth` guards routes (setup -> /setup, no session -> /login?next=).
- New pages: add a route in `src/routes.tsx` under `AppLayout`, put the page in `src/pages/`.
