import type { Scenario } from './engine'
import { acceptAtEdge } from './accept-at-edge'
import { doubleAccept } from './double-accept'
import { pauseWorker } from './pause-worker'
import { twoRequests } from './two-requests'

export const SCENARIOS: Scenario[] = [twoRequests, doubleAccept, acceptAtEdge, pauseWorker]

export { twoRequests, doubleAccept, acceptAtEdge, pauseWorker }