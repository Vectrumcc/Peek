import type { Effect, Harness, MatrixCell } from '@/lib/types'

/** Whether the item is switched on here. Unlike `effective` this ignores that a disabled MCP server is not delivered. */
export const isOn = (c: MatrixCell) => c.effect === 'include' || (c.effect === 'inherit' && !!c.inherited)

/** The effect that turns a cell on or off with the fewest overrides: follow the profile where it already says so. */
export function effectFor(c: MatrixCell, on: boolean): Effect {
  if (on) return c.inherited ? 'inherit' : 'include'
  return c.inherited ? 'exclude' : 'inherit'
}

/** The harnesses whose cell must change so that all of them are on (or off). */
export const toChange = (cells: Partial<Record<Harness, MatrixCell>>, on: boolean) =>
  (Object.entries(cells) as [Harness, MatrixCell][]).filter(([, c]) => isOn(c) !== on)

export const allOn = (cells: Partial<Record<Harness, MatrixCell>>) => toChange(cells, true).length === 0
