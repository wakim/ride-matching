import { Moon, Sun } from 'lucide-react'
import { Button } from '~/components/ui/button'
import { resolveTheme, setTheme, useTheme } from '~/lib/theme'

/**
 * Light/dark switch. The icon is driven by the '.dark' class (CSS) instead of
 * React state, so the server render and the first client paint always agree.
 */
export function ThemeToggle() {
  const theme = useTheme()

  return (
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label="Alternar tema claro/escuro"
      title="Alternar tema claro/escuro"
      onClick={() => setTheme(resolveTheme(theme) === 'dark' ? 'light' : 'dark')}
    >
      <Moon className="dark:hidden" />
      <Sun className="hidden dark:block" />
    </Button>
  )
}
