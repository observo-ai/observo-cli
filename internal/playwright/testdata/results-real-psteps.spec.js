const { test, expect } = require('@playwright/test');
async function loginAndToken() {
  await test.step('P1 Login and token', async () => {
    await test.step('P1.1 Open sign-in', async () => {});
    await test.step('P1.2 Refresh token', async () => {});
  });
}
test.beforeEach(async () => {
  await test.step('P3.1 Hook step', async () => {});
});
test('OB-7 checkout', async () => {
  await loginAndToken();
  await test.step('Open cart', async () => { expect(1).toBe(1); await test.step('nested plain', async () => {}); });
  await test.step('P2P transfer', async () => {});
  await test.step('Checkout', async () => {
    await test.step('P2.1 Accept terms', async () => {});
  });
  await test.step('Pay', async () => { expect(1).toBe(2); });
});
test('OB-8 group fails in its own body', async () => {
  await test.step('P1 Login and token', async () => {
    await test.step('P1.1 Open sign-in', async () => {});
    expect('/login').toBe('/home');
  });
});
test('OB-9 group fails before its steps', async () => {
  await test.step('P1 Login and token', async () => {
    throw new Error('page.goto: net::ERR_CONNECTION_REFUSED');
  });
});
