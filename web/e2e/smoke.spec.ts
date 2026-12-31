import { expect, test } from '@playwright/test';

// For `vite preview` without a backend (the default run). Against the whole system (E2E_BASE_URL) the home page shows
// the real hot list, and the five user-path specs cover it instead.
test.skip(Boolean(process.env.E2E_BASE_URL), 'only for vite preview without a backend');

test('home page renders the hot list placeholder', async ({ page }) => {
  await page.goto('/');
  await expect(page.getByText('热榜')).toBeVisible();
});
