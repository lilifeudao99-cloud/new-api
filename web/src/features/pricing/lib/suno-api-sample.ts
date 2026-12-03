import type { VideoSampleContext, VideoSampleLang } from './video-api-sample'

export function buildSunoSample(
  lang: VideoSampleLang,
  ctx: VideoSampleContext
): string {
  const url = `${ctx.baseUrl}${ctx.endpointPath}`
  const fetchUrl = `${ctx.baseUrl}/suno/fetch/`
  const body = JSON.stringify(
    {
      model: ctx.modelName,
      mv: 'suno-v6',
      gpt_description_prompt:
        'Warm piano music with a calm, hopeful atmosphere.',
      make_instrumental: true,
    },
    null,
    2
  )

  if (lang === 'curl') {
    return [
      `response=$(curl -fsS '${url}' \\`,
      `  -H "Authorization: Bearer $${ctx.apiKeyEnv}" \\`,
      `  -H 'Content-Type: application/json' \\`,
      `  -d '${body}')`,
      `printf '%s' "$response" | jq -e '.code == "success" and (.data | type == "string")' >/dev/null || { printf '%s\\n' "$response" >&2; exit 1; }`,
      `task_id=$(printf '%s' "$response" | jq -r '.data')`,
      'for attempt in $(seq 1 120); do',
      `  result=$(curl -fsS "${fetchUrl}$task_id" -H "Authorization: Bearer $${ctx.apiKeyEnv}")`,
      `  printf '%s' "$result" | jq -e '.code == "success"' >/dev/null || { printf '%s\\n' "$result" >&2; exit 1; }`,
      `  task_status=$(printf '%s' "$result" | jq -r '.data.status')`,
      '  case "$task_status" in',
      `    SUCCESS) printf '%s\\n' "$result" | jq '.data.data'; break ;;`,
      `    FAILURE) printf '%s\\n' "$result" | jq '.data.fail_reason' >&2; exit 1 ;;`,
      '  esac',
      '  if [ "$attempt" -eq 120 ]; then echo "Timed out waiting for music task" >&2; exit 1; fi',
      '  sleep 5',
      'done',
    ].join('\n')
  }

  if (lang === 'python') {
    return [
      'import json',
      'import os',
      'import time',
      'import requests',
      '',
      `headers = {"Authorization": f"Bearer {os.environ['${ctx.apiKeyEnv}']}"}`,
      `response = requests.post("${url}", headers=headers, json=json.loads('''${body}'''), timeout=60)`,
      'response.raise_for_status()',
      'submitted = response.json()',
      'if submitted.get("code") != "success" or not isinstance(submitted.get("data"), str):',
      '    raise RuntimeError(submitted)',
      'task_id = submitted["data"]',
      'for attempt in range(120):',
      `    response = requests.get(f"${fetchUrl}{task_id}", headers=headers, timeout=60)`,
      '    response.raise_for_status()',
      '    result = response.json()',
      '    if result.get("code") != "success":',
      '        raise RuntimeError(result)',
      '    task = result["data"]',
      '    if task["status"] == "SUCCESS":',
      '        print(task["data"])',
      '        break',
      '    if task["status"] == "FAILURE":',
      '        raise RuntimeError(task.get("fail_reason", task))',
      '    if attempt == 119:',
      '        raise TimeoutError("Timed out waiting for music task")',
      '    time.sleep(5)',
    ].join('\n')
  }

  return [
    `import { setTimeout as sleep } from 'node:timers/promises'`,
    '',
    `const headers = { Authorization: \`Bearer \${process.env.${ctx.apiKeyEnv}}\`, 'Content-Type': 'application/json' }`,
    `const response = await fetch('${url}', { method: 'POST', headers, body: JSON.stringify(${body}) })`,
    'if (!response.ok) throw new Error(await response.text())',
    'const submitted = await response.json()',
    'if (submitted.code !== "success" || typeof submitted.data !== "string") throw new Error(JSON.stringify(submitted))',
    'for (let attempt = 0; attempt < 120; attempt += 1) {',
    `  const response = await fetch(\`${fetchUrl}\${submitted.data}\`, { headers })`,
    '  if (!response.ok) throw new Error(await response.text())',
    '  const result = await response.json()',
    '  if (result.code !== "success") throw new Error(JSON.stringify(result))',
    '  const task = result.data',
    '  if (task.status === "SUCCESS") { console.log(task.data); break }',
    '  if (task.status === "FAILURE") throw new Error(task.fail_reason || JSON.stringify(task))',
    '  if (attempt === 119) throw new Error("Timed out waiting for music task")',
    '  await sleep(5000)',
    '}',
  ].join('\n')
}
