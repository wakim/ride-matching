import { useEffect, useId, useRef, type ReactNode } from 'react'
import { cn } from '~/lib/utils'

interface DialogProps {
  open: boolean
  onClose: () => void
  title: string
  description?: ReactNode
  children: ReactNode
}

/**
 * Modal on the native `<dialog>` element: focus trap, Escape and the backdrop
 * come from the platform. The panel has no shadcn Dialog and this task must not
 * add a dependency, so this is the smallest replacement.
 */
export function Dialog({ open, onClose, title, description, children }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const descriptionId = useId()

  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    if (open && !dialog.open) dialog.showModal()
    else if (!open && dialog.open) dialog.close()
  }, [open])

  return (
    <dialog
      ref={ref}
      aria-labelledby={titleId}
      aria-describedby={description ? descriptionId : undefined}
      onClose={onClose}
      onCancel={(event) => {
        event.preventDefault()
        onClose()
      }}
      onClick={(event) => {
        // The dialog lives inside clickable rows: keep its events to itself.
        event.stopPropagation()
        // A click on the backdrop targets the dialog element itself.
        if (event.target === ref.current) onClose()
      }}
      onKeyDown={(event) => event.stopPropagation()}
      className={cn(
        'm-auto w-[calc(100%-2rem)] max-w-md rounded-lg border bg-background p-0 text-foreground shadow-lg',
        'backdrop:bg-black/50 open:block',
      )}
    >
      <div className="flex flex-col gap-3 p-4">
        <div className="flex flex-col gap-1">
          <h2 id={titleId} className="text-sm font-semibold">
            {title}
          </h2>
          {description && (
            <div id={descriptionId} className="text-xs text-muted-foreground">
              {description}
            </div>
          )}
        </div>
        {children}
      </div>
    </dialog>
  )
}
