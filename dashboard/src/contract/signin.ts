import type { LimitsAnswer } from "./limits.ts";
import type { SettingsAnswer } from "./settings.ts";

/**
 * Whether a second factor is required of a person signing in with a password.
 * COPIES of `iam.SecondFactors`, held by `internal/api`'s
 * `TestTheDashboardReadsExactlyTheSignInPolicyTheEngineSends`.
 */
type SecondFactorRule = "required" | "optional";

/**
 * Who also gives their own second factor after single sign-on. COPIES of
 * `config.IssuerSecondFactors`, held by the same test.
 */
export type IssuerFactorRule = "none" | "admins" | "everyone";

/**
 * Who may still sign in with a password where the node has an issuer. COPIES
 * of `config.PasswordSignIns`, held by the same test.
 */
export type PasswordSignInRule = "everyone" | "admins" | "off";

/**
 * A sign-in policy in force: `queries.SignInPolicy` in Go, member for member.
 * Every duration is in whole seconds.
 */
interface SignInPolicy {
  second_factor: SecondFactorRule;
  /** The floor every new password is held to. */
  min_password_length: number;
  /** The longest a session lives from sign-in, however it is used. */
  session_absolute_seconds: number;
  /** How long a session lives unused. */
  session_idle_seconds: number;
  /** How long a proof of identity authorises a sensitive change. */
  step_up_seconds: number;
  issuer_second_factor: IssuerFactorRule;
  /** Always `everyone` on a node with no issuer. */
  password_sign_in: PasswordSignInRule;
}

/**
 * This node's operator limits on the company's policy, from its own file
 * (`api.auth.limits`): `queries.SignInLimits` in Go, defaults applied.
 */
interface SignInLimits {
  /** `required`: the company may not drop the second factor; `optional`: it may. */
  second_factor: SecondFactorRule;
  /** The shortest password floor the company may set. */
  min_password_length: number;
  max_session_lifetime_seconds: number;
  max_idle_timeout_seconds: number;
  max_step_up_seconds: number;
  /** The least the company may ask after single sign-on. */
  issuer_second_factor: IssuerFactorRule;
  /** The most the company may let sign in with a password. */
  password_sign_in: PasswordSignInRule;
}

/**
 * The `sign_in_policy` answer: `queries.SignInPolicyAnswer` in Go. The settings
 * are the company's, ranges narrowed to `limits`; `policy` is what `node`
 * enforces, lower only where its operator holds a value there.
 */
export interface SignInPolicyAnswer {
  node: string;
  policy: SignInPolicy;
  limits: SignInLimits;
  settings: LimitsAnswer["limits"];
  second_factor_setting: SettingsAnswer["settings"][number];
  /** Whether this node signs people in through an issuer, where `issuer_settings` apply. */
  issuer_sign_in: boolean;
  /** `sign_in.issuer_second_factor` and `sign_in.password_sign_in`, as choices. */
  issuer_settings: SettingsAnswer["settings"];
}
