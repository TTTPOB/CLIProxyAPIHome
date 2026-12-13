async page => {
  const api = 'HOME_URL/v8/management';
  const wham = 'https://chatgpt.com/backend-api/wham/';
  const reads = new Set();
  let consume = 0;
  const credits = [1, 2].map(day => ({
    id: 'credit-' + day, reset_type: 'codex_rate_limits', status: 'available',
    expires_at: new Date(Date.now() + day * 86400000).toISOString(),
  }));
  await page.context().route('**/*', async route => {
    const req = route.request();
    const url = req.url().split('?')[0];
    if (req.method() === 'GET' && ['PANEL_URL/management.html', api + '/config', api + '/credentials'].includes(url)) {
      return route.continue();
    }
    if (url.endsWith('/consume') || url.endsWith('/cooldown/reset')) consume++;
    if (url === api + '/requests/api-call' && req.method() === 'POST') {
      const call = req.postDataJSON();
      if (call.method !== 'GET' || call.url.includes('/consume')) consume++;
      else if (['alpha', 'beta'].includes(call.authIndex)) {
        const window = (seconds, used) => ({
          limit_window_seconds: seconds, used_percent: used, reset_at: Math.floor(Date.now()/1000) + seconds,
        });
        let body;
        if (call.url === wham + 'usage') {
          body = { plan_type: 'plus', rate_limit: {
            primary_window: window(18000, call.authIndex === 'alpha' ? 23 : 41),
            secondary_window: window(604800, 12),
          }};
        } else if (call.url === wham + 'rate-limit-reset-credits') {
          body = { available_count: 2, credits };
        }
        if (body) {
          reads.add(call.authIndex + ':' + call.url);
          return route.fulfill({ json: { status_code: 200, header: {}, body: JSON.stringify(body) } });
        }
      }
    }
    return route.fulfill({ status: 404, json: {} });
  });
  await page.goto('PANEL_URL/management.html');
  const button = name => page.getByRole('button', { name, exact: true });
  await button('Change').click();
  await page.getByRole('textbox', { name: 'Custom Connection URL' }).fill('HOME_URL');
  await page.getByRole('textbox', { name: 'Management Key' }).fill('panel-fixture');
  await button('Login').click();
  await page.waitForURL(url => !url.hash.includes('login'), { timeout: 5000 });
  await page.goto('PANEL_URL/management.html#/quota');
  for (const name of ['alpha.json', 'beta.json']) await page.getByText(name, { exact: true }).first().waitFor({ timeout: 5000 });
  await button('Refresh quotas on this page').click();
  await button('Reset quota').nth(1).waitFor({ timeout: 5000 });
  const text = await page.locator('body').innerText();
  for (const value of ['5-hour limit', 'Weekly limit', '77%', '59%', '88%', 'Manual resets', 'Reset 1', 'Reset 2']) {
    if (!text.includes(value)) throw Error('Missing quota detail: ' + value);
  }
  await button('Reset quota').first().click();
  await page.getByText('Reset Codex quota', { exact: true }).waitFor({ timeout: 5000 });
  const picker = page.getByRole('radiogroup', { name: 'Choose a manual reset' });
  const radios = picker.getByRole('radio');
  if (await radios.count() !== 2 || !await radios.first().isChecked() || await radios.first().inputValue() !== 'credit-1') {
    throw Error('Expected two credits and the earliest selected');
  }
  await radios.nth(1).check();
  if (!await radios.nth(1).isChecked()) throw Error('Selection did not change');
  await button('Cancel').click();
  await picker.waitFor({ state: 'hidden' });
  if (consume || reads.size !== 4) throw Error('Unexpected calls: ' + consume + '/' + reads.size);
  return 'Home login + alpha/beta; 5h 77%/59%, weekly 88%; credit-2 selected; cancelled; consume=0';
}
