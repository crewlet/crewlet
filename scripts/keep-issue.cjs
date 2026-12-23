// keep-issue.cjs keeps ONE open issue saying what a scheduled check found, for
// the workflows that run one (.github/workflows/pins.yml and harnesses.yml),
// each loading it from its own checkout through actions/github-script. One
// script, because two copies nothing compares drift (ADR-0008);
// scripts/keep-issue_test.mjs holds it (`make keep-issue-test`).
//
// The issue is found by its EXACT TITLE among the open ones, read a page at a
// time: a search is ranked and lags, and a title carrying a version would
// change whenever upstream moved, so "the one issue" could never be found
// again. A run that learns nothing new notifies nobody: an unchanged body is
// left alone, and one that says the same thing in other words (a path, an id)
// is rewritten without a comment, since an edit notifies no one.
//
// THE CALLS THAT ADD, an issue and a comment, ARE MADE ONCE EACH (`request:
// {retries: 0}`, which the action's retry plugin reads per request). It retries
// a POST answered with a server error as readily as a GET, and one GitHub had
// in fact served would leave a second issue no later run updates, or notify
// every watcher twice. The calls a retry cannot double (the listing, a body, a
// closed state) keep the workflow's `retries:`.
'use strict';

// Three further attempts at a create, 1, 4 and 9 seconds apart, as the plugin
// spaces the calls it retries.
const ATTEMPTS = 4;

const wait = (seconds) => new Promise((resolve) => setTimeout(resolve, seconds * 1000));

/**
 * keepIssue opens, rewrites or closes the issue titled title.
 *
 * @param {object} action github, context, core and, for a test, pause
 * @param {object} issue title and labels; body, what it says, "" once there is
 *   nothing to say; about, a line naming what was found, where the body's words
 *   differ from run to run; moved, the comment a change is told with; closed,
 *   the one a close is
 * @returns {Promise<number|undefined>} the open issue's number, if there is one
 */
module.exports = async function keepIssue({ github, context, core, pause = wait }, { title, labels, body, about, moved, closed }) {
  const { owner, repo } = context.repo;
  const issues = github.rest.issues;
  const comment = (issue, text) =>
    // A fresh request option for each call: the plugin writes its count of
    // attempts into it, and a shared one would carry that into the next.
    issues.createComment({ owner, repo, issue_number: issue.number, body: text, request: { retries: 0 } });

  const open = async () =>
    (await github.paginate(issues.listForRepo, { owner, repo, state: 'open', per_page: 100 }))
      .filter((issue) => !issue.pull_request && issue.title === title)
      .sort((a, b) => a.number - b.number);

  const found = await open();

  if (!body) {
    // The comment first: if it fails, the issue stays open and the next run
    // makes both.
    for (const issue of found) {
      await comment(issue, closed);
      await issues.update({ owner, repo, issue_number: issue.number, state: 'closed', state_reason: 'completed' });
      core.info(`closed #${issue.number}`);
    }
    return undefined;
  }

  // Kept in the body, unseen, for the next run to read what this one's was.
  const mark = about ? `<!-- found: ${about} -->` : '';
  const says = mark ? `${body}\n\n${mark}` : body;

  if (found.length === 0) {
    // An attempt the server answered with an error, or never answered, may have
    // landed: the listing says so before another is made. An error the request
    // itself caused (a 4xx other than a rate limit) is final.
    for (let attempt = 1; ; attempt++) {
      try {
        const { data } = await issues.create({ owner, repo, title, body: says, labels, request: { retries: 0 } });
        core.info(`opened #${data.number}`);
        return data.number;
      } catch (error) {
        const status = error.status || 0;
        if (attempt === ATTEMPTS || (status >= 400 && status < 500 && status !== 429)) throw error;
        core.warning(`creating the issue failed (${status || error.message}); reading the open issues before asking again`);
        await pause(attempt * attempt);
        const [landed] = await open();
        if (landed) return landed.number;
      }
    }
  }

  const [issue] = found;
  const said = (issue.body || '').replace(/\r\n/g, '\n');
  if (said === says) {
    core.info(`#${issue.number} already says this`);
    return issue.number;
  }
  // The comment before the rewrite: made after it, a comment that fails would
  // leave the new body and a next run with nothing to say, the watchers never
  // told.
  if (!mark || !said.endsWith(mark)) await comment(issue, moved);
  await issues.update({ owner, repo, issue_number: issue.number, body: says });
  core.info(`updated #${issue.number}`);
  return issue.number;
};
