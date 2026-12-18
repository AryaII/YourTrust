import { useState } from 'react';
import { Alert, Button, ConfigProvider, Descriptions, Typography } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { theme } from '../shared/theme';
import { normalizeUrl } from '../shared/normalizeUrl';
import type { PageInfo } from '../content/readPage';

const READ_PAGE = 'yt.readPage';

/** Injects the content script into the active tab (user gesture → activeTab) and asks it for the page info. */
export async function readActiveTab(): Promise<PageInfo> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (tab?.id === undefined) throw new Error('no active tab');
  await chrome.scripting.executeScript({ target: { tabId: tab.id }, files: ['content-script.js'] });
  return (await chrome.tabs.sendMessage(tab.id, { type: READ_PAGE })) as PageInfo;
}

export default function App({ read = readActiveTab }: { read?: () => Promise<PageInfo> }) {
  const [page, setPage] = useState<PageInfo | null>(null);
  const [error, setError] = useState<string | null>(null);
  const norm = page ? normalizeUrl(page.url) : null;

  async function onRead() {
    setError(null);
    try {
      setPage(await read());
    } catch {
      setError('无法读取当前页面');
    }
  }

  return (
    <ConfigProvider theme={theme} locale={zhCN}>
      <div style={{ padding: 16 }}>
        <Typography.Title level={4}>有据 YourTrust</Typography.Title>
        <Button type="primary" onClick={onRead}>
          读取当前页面
        </Button>
        {error && <Alert style={{ marginTop: 12 }} type="error" message={error} />}
        {page && (
          <Descriptions style={{ marginTop: 12 }} column={1} size="small">
            <Descriptions.Item label="标题">{page.title}</Descriptions.Item>
            <Descriptions.Item label="网址">{norm?.ok ? norm.url : '不支持的网址'}</Descriptions.Item>
          </Descriptions>
        )}
      </div>
    </ConfigProvider>
  );
}
