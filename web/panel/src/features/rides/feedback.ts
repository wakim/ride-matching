import { toast } from 'sonner'
import { errorMessage, type ApiResult } from '~/lib/result'

type Failure = Extract<ApiResult<never>, { ok: false }>

/** Detailed wording required by the task for the two matching conflicts. */
const DETAILED: Record<string, string> = {
  offer_not_current:
    'The offer is no longer current (it expired, is expiring, was answered, or the ride was cancelled)',
  offer_lost: 'The driver was lost: the fence changed and another ownership won',
}

function persistent(failure: Failure): boolean {
  const code = failure.error
  return (
    failure.status === 0 ||
    failure.status >= 500 ||
    failure.status === 401 ||
    (failure.status === 403 && code === 'forbidden') ||
    code === 'dependency_unavailable' ||
    code === 'network'
  )
}

/** Inline text for a failure: the API error code plus its message. */
export function failureText(failure: Failure): string {
  return failure.message ? `${failure.error}: ${failure.message}` : failure.error
}

/** Toast for a command rejection: errorMessage(code) plus context (task §5). */
export function notifyError(context: string, failure: Failure): void {
  const text = DETAILED[failure.error] ?? errorMessage(failure.error)
  const message = `${context} — ${text}`
  if (persistent(failure)) {
    toast.error(message, { description: failure.message, duration: Infinity })
  } else {
    toast.error(message)
  }
}

/** Toast for an exception thrown by a server function instead of returning an ApiResult. */
export function notifyUnexpected(context: string, error: unknown): void {
  const description = error instanceof Error ? error.message : String(error)
  toast.error(`${context} — Erro inesperado`, { description, duration: Infinity })
}

/** Network failures keep the same idempotency key and offer a retry action. */
export function notifyNetworkRetry(
  context: string,
  failure: Failure,
  retry: () => void,
): void {
  toast.error(`${context} — ${failure.message || errorMessage('network')}`, {
    duration: Infinity,
    action: { label: 'Tentar novamente', onClick: retry },
  })
}