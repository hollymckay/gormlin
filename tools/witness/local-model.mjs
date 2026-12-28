// Clicks shared by mcp-results.mjs and schedule-end.mjs: connect the scripted model and open an Admin page.

export async function admin(page, section) {
  await page.getByRole('tab', { name: 'Admin', exact: true }).click();
  await page.getByText(section, { exact: true }).first().click();
}

// kind is the form's host choice; only an OpenRouter host may say that its model takes images.
export async function connectModel(page, port, kind = 'custom', key = 'witness-not-a-secret') {
  await admin(page, 'Providers');
  await page.getByRole('button', { name: 'Add an OpenAI-compatible host', exact: true }).click();
  const form = page.getByRole('form', { name: 'Add an OpenAI-compatible host' });
  await form.getByLabel('Host', { exact: true }).selectOption(kind);
  await form.getByLabel('Base URL').fill('http://127.0.0.1:' + port + '/v1');
  await form.getByLabel('Display name').fill('Witness mock');
  await form.getByLabel('API key').fill(key);
  await form.locator('input[type=radio][value=operator]').check();
  await form.getByLabel('Input dollars per million tokens').fill('0.01');
  await form.getByLabel('Output dollars per million tokens').fill('0.01');
  await form.getByRole('button', { name: 'Connect', exact: true }).click();
  await form.getByText(/Connected\. 1 model found/).waitFor({ timeout: 30000 });
  await form.getByRole('button', { name: 'Done', exact: true }).click();
  await page.getByRole('tab', { name: 'Chat', exact: true }).click();
  await page.getByLabel('Message', { exact: true }).waitFor({ timeout: 30000 });
  const picker = page.getByRole('button', { name: /Message model|Selected model for next message/ });
  const model = page.getByRole('button', { name: /witness-model/ }).first();
  await picker.click();
  if (!await model.isVisible()) { await page.reload(); await picker.click(); }
  await model.click({ timeout: 25000 });
}

export async function fullTier(page) {
  await page.getByRole('button', { name: /^Permission tier:/ }).click();
  await page.getByRole('option', { name: /^Full/ }).click();
  await page.getByRole('button', { name: /^Permission tier: Full/ }).waitFor();
}
