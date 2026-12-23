import { Space, Typography } from 'antd';
import type { components } from '../api/schema';
import { safeHref } from '../lib/urlInput';

type MaterialRef = components['schemas']['MaterialRef'];

function formatSize(bytes: number): string {
  if (bytes >= 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
  return `${Math.max(1, Math.round(bytes / 1024))} KB`;
}

/** An outside link: http(s) only, opened in a new tab without referrer or opener. Anything else is text. */
export function ExternalLink({ url, children }: { url: string; children?: string }) {
  const href = safeHref(url);
  if (!href) return <Typography.Text>{children ?? url}</Typography.Text>;
  return (
    <Typography.Link href={href} target="_blank" rel="noopener noreferrer nofollow ugc">
      {children ?? url}
    </Typography.Link>
  );
}

/**
 * Uploaded materials as download links (「材料：PDF 1（120 KB）」), in the server's order. The `download_url` is
 * short-lived (15 minutes for bounty submissions, CI-C-005 (1)); reading the page again gives fresh links.
 */
export function MaterialLinks({ materials }: { materials: readonly MaterialRef[] }) {
  if (materials.length === 0) return null;
  return (
    <Space wrap data-testid="material-links">
      <Typography.Text>材料：</Typography.Text>
      {materials.map((m, i) => (
        <ExternalLink key={m.id} url={m.download_url}>
          {`${m.mime === 'application/pdf' ? 'PDF' : '图片'} ${i + 1}（${formatSize(m.size_bytes)}）`}
        </ExternalLink>
      ))}
    </Space>
  );
}
