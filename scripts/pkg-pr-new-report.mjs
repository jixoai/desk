const marker = '<!-- pkg-pr-new:desk-preview -->';
const repository = process.env.GITHUB_REPOSITORY;
const token = process.env.GH_TOKEN;
const number = process.env.PR_NUMBER;
const sha = process.env.PREVIEW_SHA;
const result = process.env.PREVIEW_RESULT;
const url = process.env.PREVIEW_URL;
const runId = process.env.RUN_ID;

if (!repository || !token || !/^\d+$/.test(number ?? '') || !/^[0-9a-f]{40}$/.test(sha ?? '') || !/^\d+$/.test(runId ?? '')) {
  throw new Error('Missing or invalid PR preview report metadata.');
}
if (!['success', 'failure'].includes(result ?? '')) throw new Error('Unexpected preview result.');
if (result === 'success' && url !== `https://pkg.pr.new/@fde2e/desk@${sha.slice(0, 7)}`) {
  throw new Error('The successful preview URL does not match the PR commit.');
}

const api = `https://api.github.com/repos/${repository}`;
async function github(path, options = {}) {
  const response = await fetch(`${api}/${path}`, {
    ...options,
    headers: {
      authorization: `Bearer ${token}`,
      accept: 'application/vnd.github+json',
      'x-github-api-version': '2022-11-28',
      ...(options.body ? { 'content-type': 'application/json' } : {}),
      ...options.headers,
    },
  });
  if (!response.ok) {
    const detail = await response.text();
    throw new Error(`GitHub API ${response.status} for ${path}: ${detail}`);
  }
  return response.status === 204 ? null : response.json();
}

const pr = await github(`pulls/${number}`);
if (pr.state !== 'open' || pr.head.sha !== sha) {
  console.log(`Skipping stale preview report for PR #${number}.`);
  process.exit(0);
}

const shortSha = sha.slice(0, 12);
const runUrl = `https://github.com/${repository}/actions/runs/${runId}`;
const body = result === 'success'
  ? `${marker}\n### PR preview ready\n\nCommit: \`${shortSha}\`\n\n\`\`\`sh\nnpm install -g '${url}'\n\`\`\`\n\n[Build and test logs](${runUrl})`
  : `${marker}\n### PR preview failed\n\nThe preview build, tests, or publication failed for commit \`${shortSha}\`.\n\n[View workflow logs](${runUrl})`;

let existing;
for (let page = 1; ; page++) {
  const comments = await github(`issues/${number}/comments?per_page=100&page=${page}`);
  existing = comments.find(comment => comment.body?.includes(marker));
  if (existing || comments.length < 100) break;
}

if (existing) {
  await github(`issues/comments/${existing.id}`, { method: 'PATCH', body: JSON.stringify({ body }) });
} else {
  await github(`issues/${number}/comments`, { method: 'POST', body: JSON.stringify({ body }) });
}
