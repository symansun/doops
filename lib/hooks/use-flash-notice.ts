import { useCallback, useEffect, useRef, useState } from "react"

export function useFlashNotice(durationMs = 2400) {
  const [notice, setNotice] = useState("")
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const flashNotice = useCallback(
    (text: string) => {
      setNotice(text)
      if (timerRef.current) clearTimeout(timerRef.current)
      timerRef.current = setTimeout(() => {
        timerRef.current = null
        setNotice("")
      }, durationMs)
    },
    [durationMs],
  )

  const clearNotice = useCallback(() => {
    if (timerRef.current) {
      clearTimeout(timerRef.current)
      timerRef.current = null
    }
    setNotice("")
  }, [])

  useEffect(
    () => () => {
      if (timerRef.current) clearTimeout(timerRef.current)
    },
    [],
  )

  return [notice, flashNotice, clearNotice] as const
}
