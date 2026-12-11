/** Serializable result of every server-side call; HTTP errors never throw across the server function. */
export type ApiResult<T> =
  | { ok: true; status: number; data: T }
  | { ok: false; status: number; error: string; message: string }

/** Portuguese messages for the error codes in docs/contracts/http-api.md (C19). */
export const ERROR_MESSAGES: Record<string, string> = {
  unauthorized: 'Sessão expirada. Atualize a página.',
  forbidden: 'Você não tem permissão para esta operação.',
  invalid_query: 'Parâmetros inválidos.',
  invalid_body: 'Dados enviados são inválidos.',
  missing_idempotency_key: 'Chave de idempotência obrigatória.',
  outside_area: 'O ponto está fora da área de Rio de Janeiro.',
  not_found: 'Não encontrado.',
  dependency_unavailable: 'Serviço temporariamente indisponível.',
  not_your_offer: 'Esta oferta não é para o seu carro.',
  offer_not_current: 'A oferta não é mais a atual.',
  offer_lost: 'A oferta foi perdida para outro carro.',
  invalid_state: 'A corrida não está no estado para esta ação.',
  invalid_mode: 'Modo inválido.',
  too_far: 'Muito distante do ponto esperado.',
  no_position: 'Posição não disponível.',
  kafka_unavailable: 'Kafka indisponível.',
  batch_too_large: 'Lote muito grande.',
  body_too_large: 'Corpo da requisição muito grande.',
  network: 'Não foi possível conectar ao servidor.',
}

/** Human-readable message for an API error code; unknown codes get a generic fallback (C19). */
export function errorMessage(code: string | undefined): string {
  if (!code) return 'Erro inesperado. Tente novamente.'
  return ERROR_MESSAGES[code] ?? `Erro inesperado (${code}).`
}

export function ok<T>(status: number, data: T): ApiResult<T> {
  return { ok: true, status, data }
}

export function fail<T = never>(status: number, error: string, message: string): ApiResult<T> {
  return { ok: false, status, error, message }
}