import { createFileRoute } from '@tanstack/react-router'

/** Liveness probe used by the I06 Kubernetes manifests. */
export const Route = createFileRoute('/healthz')({
  server: {
    handlers: {
      GET: () =>
        new Response('ok', {
          status: 200,
          headers: { 'content-type': 'text/plain; charset=utf-8' },
        }),
    },
  },
})