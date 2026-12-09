/**
 * Settings › Sign-in policy: the company's `sign_in` block, changed in place
 * through the shared setting editor, beside this node's limits (ADR-0152).
 *
 * Where the node signs people in through an issuer (ADR-0185), its two
 * choices are drawn too: who also gives their own second factor after single
 * sign-on, and who may still sign in with a password. A node with no issuer
 * draws neither, since it enforces neither.
 */

import { Callout, Card, InlineCode, PageNote, SettingsTable } from "@crewlethq/ui";
import { ClockGlyph, KeyGlyph, ServerGlyph } from "@crewlethq/icons/glyphs";
import { LimitSetting } from "~/components/LimitSetting.tsx";
import { TextSetting } from "~/components/TextSetting.tsx";
import { QueryState } from "~/components/common.tsx";
import type {
  IssuerFactorRule,
  PasswordSignInRule,
  SignInPolicyAnswer,
} from "~/contract/signin.ts";
import { fmtSetting, plural } from "~/lib/format.ts";
import type { LimitRow } from "~/lib/limits.ts";
import { FROM_NODE_FILE } from "~/lib/nodeFile.ts";
import { useQuery } from "~/lib/useQuery.ts";

const AREA = "Sign-in policy";
const REREAD = "Reload to see the sign-in policy as it is now.";

/** The company document's keys, as the engine's rows name them. */
const KEYS = {
  password: "sign_in.min_password_length",
  lifetime: "sign_in.session_lifetime_seconds",
  idle: "sign_in.idle_timeout_seconds",
  stepUp: "sign_in.step_up_seconds",
} as const;

/** The issuer's two choices, as the engine's rows name them. */
const ISSUER_KEYS = {
  factor: "sign_in.issuer_second_factor",
  passwords: "sign_in.password_sign_in",
} as const;

/** Whom `issuer_second_factor` asks, in a person's words. */
export function issuerFactorWords(value: string): string {
  const words: Record<IssuerFactorRule, string> = {
    none: "Nobody",
    admins: "Admins",
    everyone: "Everyone",
  };
  return words[value as IssuerFactorRule] ?? value;
}

/** Whom `password_sign_in` lets in, in a person's words. */
export function passwordSignInWords(value: string): string {
  const words: Record<PasswordSignInRule, string> = {
    everyone: "Everyone",
    admins: "Admins only",
    off: "Nobody",
  };
  return words[value as PasswordSignInRule] ?? value;
}

const characters = (n: number) => plural(n, "character");
const factorWords = (required: boolean) =>
  required ? "Required at every sign-in" : "Optional, each person chooses";

export function SignInPolicy() {
  const { data, loading, error, refusal, detail, refetch } = useQuery("sign_in_policy", undefined, {
    pollMs: 300_000,
  });
  return (
    <>
      <PageNote>
        How people sign in and how long a session lasts, within this node&rsquo;s limits.
      </PageNote>
      <QueryState error={error} refusal={refusal} detail={detail} loading={loading && !data}>
        {data && <Policy answer={data} onApplied={refetch} />}
      </QueryState>
    </>
  );
}

function Policy({ answer, onApplied }: { answer: SignInPolicyAnswer; onApplied: () => void }) {
  const row = (key: string): LimitRow | undefined => answer.settings.find((r) => r.key === key);
  const password = row(KEYS.password);
  const lifetime = row(KEYS.lifetime);
  const idle = row(KEYS.idle);
  const stepUp = row(KEYS.stepUp);
  const held = heldWords(answer);
  const limit = (
    cap: LimitRow | undefined,
    label: string,
    counted?: { words: (n: number) => string; unit: string },
  ) =>
    cap && (
      <LimitSetting
        cap={cap}
        label={label}
        area={AREA}
        reread={REREAD}
        onApplied={onApplied}
        {...counted}
      />
    );
  return (
    <>
      <Card padding="none">
        <Card.Header icon={<KeyGlyph size="sm" />} count={password ? 2 : 1}>
          <Card.Title id="sign-in-signing">Signing in</Card.Title>
        </Card.Header>
        <SettingsTable aria-labelledby="sign-in-signing">
          <TextSetting
            row={answer.second_factor_setting}
            label="Two-step verification"
            area={AREA}
            reread={REREAD}
            onApplied={onApplied}
            words={(v) => factorWords(v === true)}
            switchWords={{ on: "Required", off: "Optional" }}
            hint="Required asks every password sign-in for an authenticator code."
          />
          {limit(password, "Shortest password", { words: characters, unit: "characters" })}
        </SettingsTable>
      </Card>
      {answer.issuer_sign_in && (
        <Card padding="none">
          <Card.Header
            icon={<KeyGlyph size="sm" />}
            count={answer.issuer_settings.length}
            subtitle="This node signs people in through your company’s single sign-on."
          >
            <Card.Title id="sign-in-issuer">Single sign-on</Card.Title>
          </Card.Header>
          <SettingsTable aria-labelledby="sign-in-issuer">
            {answer.issuer_settings.map((row) =>
              row.key === ISSUER_KEYS.factor ? (
                <TextSetting
                  key={row.key}
                  row={row}
                  label="Also asks for an authenticator code"
                  area={AREA}
                  reread={REREAD}
                  onApplied={onApplied}
                  words={(v) => issuerFactorWords(String(v))}
                  choiceWords={issuerFactorWords}
                  hint="After single sign-on, whom Crewlet also asks for their own authenticator code."
                />
              ) : row.key === ISSUER_KEYS.passwords ? (
                <TextSetting
                  key={row.key}
                  row={row}
                  label="Sign in with a password"
                  area={AREA}
                  reread={REREAD}
                  onApplied={onApplied}
                  words={(v) => passwordSignInWords(String(v))}
                  choiceWords={passwordSignInWords}
                  hint="Who may still sign in with a password. Admins only keeps a way in while single sign-on is down."
                />
              ) : null,
            )}
          </SettingsTable>
        </Card>
      )}
      <Card padding="none">
        <Card.Header
          icon={<ClockGlyph size="sm" />}
          count={[lifetime, idle, stepUp].filter(Boolean).length}
          subtitle="A shorter limit ends sessions past it at their next request. A longer one applies to people who sign in after it."
        >
          <Card.Title id="sign-in-sessions">Sessions</Card.Title>
        </Card.Header>
        <SettingsTable aria-labelledby="sign-in-sessions">
          {limit(lifetime, "Longest a session lives")}
          {limit(idle, "Signed out when unused for")}
          {limit(stepUp, "A sensitive change asks again after")}
        </SettingsTable>
      </Card>
      {held.length > 0 && (
        <Callout variant="info" role="status">
          <span>
            Node <InlineCode>{answer.node}</InlineCode> holds {held.join(", ")}, the limit its
            operator set.
          </span>
        </Callout>
      )}
      <Card padding="none">
        <Card.Header
          icon={<ServerGlyph size="sm" />}
          count={answer.issuer_sign_in ? 7 : 5}
          subtitle="Set in the node’s configuration file. The company’s choices stay within them."
        >
          <Card.Title id="sign-in-limits">This node&rsquo;s limits</Card.Title>
        </Card.Header>
        <SettingsTable aria-labelledby="sign-in-limits">
          <SettingsTable.Row
            label="Two-step verification"
            settingKey="api.auth.limits.second_factor"
            source={FROM_NODE_FILE}
          >
            {answer.limits.second_factor === "required"
              ? "Always required"
              : "The company may make it optional"}
          </SettingsTable.Row>
          <SettingsTable.Row
            label="Shortest password the company may allow"
            settingKey="api.auth.limits.min_password_length"
            source={FROM_NODE_FILE}
          >
            {characters(answer.limits.min_password_length)}
          </SettingsTable.Row>
          <SettingsTable.Row
            label="Longest session"
            settingKey="api.auth.limits.max_session_lifetime"
            source={FROM_NODE_FILE}
          >
            {fmtSetting(answer.limits.max_session_lifetime_seconds)}
          </SettingsTable.Row>
          <SettingsTable.Row
            label="Longest unused session"
            settingKey="api.auth.limits.max_idle_timeout"
            source={FROM_NODE_FILE}
          >
            {fmtSetting(answer.limits.max_idle_timeout_seconds)}
          </SettingsTable.Row>
          <SettingsTable.Row
            label="Longest step-up window"
            settingKey="api.auth.limits.max_step_up"
            source={FROM_NODE_FILE}
          >
            {fmtSetting(answer.limits.max_step_up_seconds)}
          </SettingsTable.Row>
          {answer.issuer_sign_in && (
            <>
              <SettingsTable.Row
                label="Authenticator code after single sign-on, at least"
                settingKey="api.auth.limits.issuer_second_factor"
                source={FROM_NODE_FILE}
              >
                {issuerFactorWords(answer.limits.issuer_second_factor)}
              </SettingsTable.Row>
              <SettingsTable.Row
                label="Password sign-in, at most"
                settingKey="api.auth.limits.password_sign_in"
                source={FROM_NODE_FILE}
              >
                {passwordSignInWords(answer.limits.password_sign_in)}
              </SettingsTable.Row>
            </>
          )}
        </SettingsTable>
      </Card>
    </>
  );
}

/** Each company value this node enforces lower than the document says, in words. */
export function heldWords(answer: SignInPolicyAnswer): string[] {
  const out: string[] = [];
  const value = (key: string) => answer.settings.find((r) => r.key === key)?.value;
  if (answer.second_factor_setting.value === false && answer.policy.second_factor === "required") {
    out.push("two-step verification to required");
  }
  const password = value(KEYS.password);
  if (password !== undefined && answer.policy.min_password_length > password) {
    out.push(`the shortest password to ${characters(answer.policy.min_password_length)}`);
  }
  const lower = (key: string, enforced: number, what: string) => {
    const v = value(key);
    if (v !== undefined && enforced < v) out.push(`${what} to ${fmtSetting(enforced)}`);
  };
  lower(KEYS.lifetime, answer.policy.session_absolute_seconds, "sessions");
  lower(KEYS.idle, answer.policy.session_idle_seconds, "an unused session");
  lower(KEYS.stepUp, answer.policy.step_up_seconds, "the step-up window");
  if (answer.issuer_sign_in) {
    const chosen = (key: string) => answer.issuer_settings.find((r) => r.key === key)?.value;
    const factor = chosen(ISSUER_KEYS.factor);
    if (factor !== undefined && factor !== answer.policy.issuer_second_factor) {
      out.push(
        `the code after single sign-on to ${issuerFactorWords(answer.policy.issuer_second_factor).toLowerCase()}`,
      );
    }
    const passwords = chosen(ISSUER_KEYS.passwords);
    if (passwords !== undefined && passwords !== answer.policy.password_sign_in) {
      out.push(
        `password sign-in to ${passwordSignInWords(answer.policy.password_sign_in).toLowerCase()}`,
      );
    }
  }
  return out;
}
