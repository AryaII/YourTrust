import type { ThemeConfig } from 'antd';

/** Copy of web/src/theme.ts: keep `theme` identical in both (checked by scripts/check-build.mjs). */
export const theme: ThemeConfig = {
  token: {
    colorPrimary: '#1f6feb',
    colorSuccess: '#2da44e',
    colorWarning: '#bf8700',
    colorError: '#cf222e',
    borderRadius: 6,
    fontFamily:
      "-apple-system, BlinkMacSystemFont, 'Segoe UI', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', sans-serif",
  },
};
