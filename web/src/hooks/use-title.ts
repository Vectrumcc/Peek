import { useEffect } from 'react'

/** Names the browser tab while the calling page is shown. */
export function useTitle(title: string) {
  useEffect(() => {
    document.title = title ? `${title} · Peek` : 'Peek'
    return () => {
      document.title = 'Peek'
    }
  }, [title])
}
