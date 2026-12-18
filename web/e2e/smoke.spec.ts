import { expect, test } from '@playwright/test';

test('home page renders the hot list placeholder', async ({ page }) => {
  await page.goto('/');
  await expect(page.getByText('热榜')).toBeVisible();
});
