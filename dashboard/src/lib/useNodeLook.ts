/**
 * A look inside one node: what it logged, what runs on its machine, or what its
 * engine is busy with.
 *
 * OVER REST, NEVER THE SOCKET. The node watches itself for seconds before it
 * answers, and the socket runs four questions at once, so the page's own would
 * wait behind it. And a REST refusal carries the engine's sentence, which names
 * the node and what it is doing.
 *
 * ASKED ONCE, NEVER POLLED: an answer is of its moment, it is read for longer
 * than any poll waits, and the node works for each. `reload` looks again.
 */

import { NODE_ORDER_TIMEOUT_MS } from "~/contract/fleet.ts";
import type { NodeLogAnswer, NodeProfileAnswer, NodeProgramsAnswer } from "~/contract/nodeLooks.ts";
import { pathSegment, rest } from "~/protocol/index.ts";
import { edgeAt } from "./range.ts";
import { questionError, useRest, type RestResult } from "./useRest.ts";

/** What there is to look at, each by its question, and what that answers. */
export interface NodeLooks {
  node_log: NodeLogAnswer;
  node_programs: NodeProgramsAnswer;
  node_profile: NodeProfileAnswer;
}

/** The route each is asked at, which a node whose engine is down answers too. */
const ROUTES: Readonly<Record<keyof NodeLooks, string>> = {
  node_log: "log",
  node_programs: "programs",
  node_profile: "profile",
};

/** What narrows a look. One left "" is not sent. */
export type LookParams = Readonly<Record<string, string>>;

async function look<K extends keyof NodeLooks>(
  what: K,
  node: string,
  params: LookParams,
  signal?: AbortSignal,
): Promise<NodeLooks[K]> {
  const search = new URLSearchParams(Object.entries(params).filter(([, value]) => value !== ""));
  const answer = await rest.request(
    "GET",
    `/fleet/${pathSegment(ROUTES[what])}/${pathSegment(node)}?${search.toString()}`,
    { signal, timeoutMs: NODE_ORDER_TIMEOUT_MS },
  );
  return answer.body as NodeLooks[K];
}

/**
 * Look, and again where another node or other parameters are asked for. `lastMs`
 * is a window that ends as the look is asked, by its length: its start is told
 * the node, and is no part of what makes it another look a second later.
 */
export function useNodeLook<K extends keyof NodeLooks>(
  what: K,
  node: string,
  params: LookParams = {},
  lastMs?: number,
): RestResult<NodeLooks[K]> {
  return useRest(
    `${what} ${node}?${JSON.stringify([params, lastMs])}`,
    (signal) =>
      look(
        what,
        node,
        lastMs === undefined ? params : { ...params, since: edgeAt(Date.now() - lastMs) },
        signal,
      ),
    { refetchOnReconnect: "unreached" },
  );
}

/**
 * One look, for a page after the first. A `query` METHOD, so the gates that read
 * the kind written at each call read this one's too.
 */
export const nodeLooks = {
  async query<K extends keyof NodeLooks>(
    what: K,
    node: string,
    params: LookParams,
    signal?: AbortSignal,
  ): Promise<NodeLooks[K]> {
    try {
      return await look(what, node, params, signal);
    } catch (err) {
      throw questionError(err);
    }
  },
};
