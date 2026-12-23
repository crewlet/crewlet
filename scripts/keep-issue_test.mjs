// keep-issue_test.mjs holds scripts/keep-issue.cjs, the one script the
// scheduled checks keep their issues with, against a stand-in for GitHub: no
// network, no dependency (`make keep-issue-test`).
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import test from 'node:test';

const keepIssue = createRequire(import.meta.url)('./keep-issue.cjs');

const TITLE = 'a pin behind upstream';
const says = (body) => ({ title: TITLE, labels: ['dependencies'], body, moved: 'it moved', closed: 'it is current' });

/** github is the stand-in: its open issues, and every call that wrote, in order. */
function standIn(open = [], fail = () => undefined) {
  const wrote = [];
  const write = (name) => async (asked) => {
    wrote.push({ name, ...asked });
    const error = fail(name, wrote, open);
    if (error) throw error;
    if (name === 'create') open.push({ number: 90, title: asked.title, body: asked.body });
    return { data: { number: 90 } };
  };
  return {
    wrote,
    action: {
      github: {
        paginate: async () => structuredClone(open),
        rest: { issues: { listForRepo: {}, create: write('create'), createComment: write('comment'), update: write('update') } },
      },
      context: { repo: { owner: 'o', repo: 'r' } },
      core: { info() {}, warning() {} },
      pause: async () => {},
    },
  };
}

const answered = (status) => Object.assign(new Error(`HTTP ${status}`), { status });
const names = (wrote) => wrote.map(({ name }) => name);

test('what a check found opens an issue under its title and labels', async () => {
  const { action, wrote } = standIn();
  assert.equal(await keepIssue(action, says('found')), 90);
  assert.equal(wrote.length, 1);
  assert.deepEqual({ ...wrote[0], request: undefined }, {
    name: 'create', owner: 'o', repo: 'r', title: TITLE, body: 'found', labels: ['dependencies'], request: undefined,
  });
});

test('nothing found and no issue open writes nothing', async () => {
  const { action, wrote } = standIn();
  assert.equal(await keepIssue(action, says('')), undefined);
  assert.deepEqual(wrote, []);
});

test('an issue that already says it is left alone, whatever its line endings', async () => {
  const { action, wrote } = standIn([{ number: 7, title: TITLE, body: 'one\r\ntwo' }]);
  assert.equal(await keepIssue(action, says('one\ntwo')), 7);
  assert.deepEqual(wrote, []);
});

test('a changed finding is told in a comment before the issue is rewritten', async () => {
  const { action, wrote } = standIn([{ number: 7, title: TITLE, body: 'old' }]);
  assert.equal(await keepIssue(action, says('new')), 7);
  assert.deepEqual(names(wrote), ['comment', 'update']);
  assert.equal(wrote[0].body, 'it moved');
  assert.equal(wrote[1].body, 'new');
});

test('the same finding in other words is rewritten and told to nobody', async () => {
  const { action, wrote } = standIn();
  await keepIssue(action, { ...says('at /tmp/1'), about: 'spend' });
  await keepIssue(action, { ...says('at /tmp/2'), about: 'spend' });
  assert.deepEqual(names(wrote), ['create', 'update']);
  assert.match(wrote[1].body, /^at \/tmp\/2\n/);
});

test('another finding is told, in the same words or others', async () => {
  for (const body of ['at /tmp/1', 'at /tmp/2']) {
    const { action, wrote } = standIn();
    await keepIssue(action, { ...says('at /tmp/1'), about: 'spend' });
    await keepIssue(action, { ...says(body), about: 'limit, spend' });
    assert.deepEqual(names(wrote), ['create', 'comment', 'update']);
  }
});

test('a comment that fails leaves the old body, so the next run tells the change', async () => {
  const { action, wrote } = standIn([{ number: 7, title: TITLE, body: 'old' }], (name) => name === 'comment' && answered(502));
  await assert.rejects(keepIssue(action, says('new')), /502/);
  assert.deepEqual(names(wrote), ['comment']);
});

test('nothing left to say closes every issue of the title, each told first', async () => {
  const { action, wrote } = standIn([{ number: 9, title: TITLE, body: 'b' }, { number: 7, title: TITLE, body: 'a' }]);
  assert.equal(await keepIssue(action, says('')), undefined);
  assert.deepEqual(wrote.map(({ name, issue_number, state }) => [name, issue_number, state]), [
    ['comment', 7, undefined], ['update', 7, 'closed'], ['comment', 9, undefined], ['update', 9, 'closed'],
  ]);
});

test('another title and a pull request of the same title are not the issue', async () => {
  const { action, wrote } = standIn([
    { number: 3, title: `${TITLE} again`, body: 'found' },
    { number: 4, title: TITLE, body: 'found', pull_request: {} },
  ]);
  assert.equal(await keepIssue(action, says('found')), 90);
  assert.deepEqual(names(wrote), ['create']);
});

test('a create the server failed is asked again', async () => {
  const { action, wrote } = standIn([], (name, wrote) => wrote.length < 3 && answered(502));
  assert.equal(await keepIssue(action, says('found')), 90);
  assert.deepEqual(names(wrote), ['create', 'create', 'create']);
});

test('a create that failed and landed is not made twice', async () => {
  const { action, wrote } = standIn([], (_, __, open) => {
    open.push({ number: 91, title: TITLE, body: 'found' });
    return answered(502);
  });
  assert.equal(await keepIssue(action, says('found')), 91);
  assert.deepEqual(names(wrote), ['create']);
});

test('a create the request itself got wrong is final', async () => {
  const { action, wrote } = standIn([], () => answered(422));
  await assert.rejects(keepIssue(action, says('found')), /422/);
  assert.deepEqual(names(wrote), ['create']);
});

test('a create that never lands gives up', async () => {
  const { action, wrote } = standIn([], () => answered(500));
  await assert.rejects(keepIssue(action, says('found')), /500/);
  assert.equal(wrote.length, 4);
});

test('the retry plugin never repeats a call that adds', async () => {
  const added = [];
  for (const open of [[], [{ number: 7, title: TITLE, body: 'old' }]]) {
    const { action, wrote } = standIn(open);
    await keepIssue(action, says('new'));
    added.push(...wrote.filter(({ name }) => name !== 'update'));
  }
  assert.deepEqual(added.map(({ name, request }) => [name, request.retries]), [['create', 0], ['comment', 0]]);
  assert.notEqual(added[0].request, added[1].request);
});
