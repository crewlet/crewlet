/**
 * The tracker a company runs: the engine's own (`worklet`), Jira, an app that
 * an installed module connects (`vendor`), or none. COPIES of
 * `config.TrackerBackends` and `api.VendorService`, held to them both ways by
 * `internal/api`'s `TestTheDashboardKnowsExactlyTheServicesTheEngineSends`.
 * Which app a `vendor` is, a reader holding Worklet is told on the `viewer`
 * answer (`tracker_vendor`).
 */
type TrackerBackend = "worklet" | "jira" | "vendor" | "none";

/**
 * The knowledge base a company runs: the engine's own (`doclet`), Confluence,
 * an app that an installed module connects (`vendor`), or none. COPIES of
 * `config.KnowledgeBackends` and `api.VendorService`, held by the same gate.
 * Which app a `vendor` is, a reader holding Doclet is told on the `viewer`
 * answer (`knowledge_vendor`).
 */
type KnowledgeBackend = "doclet" | "confluence" | "vendor" | "none";

/**
 * The chat a company runs: Chatlet (`chatlet`), a vendor's (`vendor`, through
 * a connection to a module that is a chat), or none. COPIES of
 * `config.ChatBackends`, held by the same gate. A POSTURE rather than a
 * product: which vendor's, a reader holding Chatlet is told on the `viewer`
 * answer (`chat_vendor`).
 */
type ChatBackend = "chatlet" | "vendor" | "none";

/**
 * The git host a company runs: Gitlet (`gitlet`, the document's
 * `code.backend: gitlet`) or none, which an unset `code.backend` reads as.
 * COPIES of `config.CodeBackends`, held by the same gate. No vendor stands in
 * Gitlet's place: a company's repositories on another code host are
 * integrations its seats call, never a host the dashboard draws instead, so
 * `none` is the answer whatever else the company runs.
 */
type CodeBackend = "gitlet" | "none";

/**
 * Which tracker, knowledge base, chat and git host the company runs, as the
 * ENGINE resolved them: `services` on the org projection (`api.OrgServices`
 * in Go), carried by the socket snapshot's `org`, every `org` push and
 * `GET /org`, to every reader. A backend the document leaves empty is
 * resolved there (the vendor whose block is connected, else the engine's own;
 * none for the git host), so a screen never derives it again.
 *
 * WHICH OF THE DASHBOARD'S OWN SURFACES EXIST: a tracker other than `worklet`
 * means the company has no Worklet, a knowledge base other than `doclet` that
 * it has no Doclet, a chat other than `chatlet` that it has no Chatlet, a git
 * host other than `gitlet` that it has no Gitlet, and every question about the
 * one it lacks is refused. Absent from the projection only on `{}`, a node
 * running no company, which is "not known yet" and never "none".
 */
export interface OrgServices {
  tracker: TrackerBackend;
  knowledge: KnowledgeBackend;
  chat: ChatBackend;
  code: CodeBackend;
  /**
   * The mail domain at which every agent has an address, its handle in front
   * of it (`maya@agents.example.com`). Absent while the settings have the
   * agents' email off, and then no agent has one.
   */
  email?: string;
  /**
   * Which of the four THE NODE THAT ANSWERED serves only once it restarts,
   * each by its key here: the engine's own services the company turned on
   * while that node was already running without them. Until it restarts every
   * question about one is refused there (`native_backend_needs_restart`), so
   * its places are not drawn and its address says what brings it
   * (`app/ServiceNotice.tsx`). Absent where the node serves everything the
   * company runs.
   */
  restart?: string[];
}
