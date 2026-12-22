import { useEffect, useRef, useState } from 'react';
import { Button, Col, Empty, Form, Input, List, Row, Space, Spin, Tag, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { asUiError, unwrap } from '../api/query';
import { ClaimCard } from '../components/ClaimCard';
import { QueryError } from '../components/QueryError';
import { StartClaimEntry } from '../components/StartClaimEntry';
import { track } from '../lib/telemetry';
import { checkUrlInput, domainHash } from '../lib/urlInput';
import { charLength, MAX_KEYWORD_LENGTH, pageParam } from '../lib/claimRules';

/*
 * Keyword search: 1 to 100 characters after trimming; an empty keyword sends nothing (spec 13.2 说法搜索).
 * Neither box has a native maxLength: it would cut a pasted text silently (a cut URL is another URL), so an
 * over-long input is refused with a message instead.
 */
const PAGE_SIZE = 20;
export const LOOKUP_UNAVAILABLE = '暂时无法查询，请稍后重试';

/** A keyword submit from the box; `seq` makes a repeated submit of the same keyword a new one. */
export interface Submit {
  q: string;
  seq: number;
}

function KeywordResults({
  q,
  page,
  submit,
  onPage,
}: {
  q: string;
  page: number;
  submit: Submit | null;
  onPage: (p: number) => void;
}) {
  const query = useQuery({
    queryKey: ['claims', 'search', q, page],
    queryFn: () =>
      unwrap(api.GET('/api/v1/claims', { params: { query: { q, page, page_size: PAGE_SIZE } } })),
  });

  // search_submitted (spec 12.2): once per submit from the box (not for paging, a reload or an opened link),
  // with keyword length and result count only, never the keyword itself (12.4). `total` is null when the
  // source cannot count cheaply; then the count is that of the first page (at most 20).
  const tracked = useRef<number | null>(null);
  useEffect(() => {
    if (!submit || submit.q !== q || page !== 1 || !query.data || tracked.current === submit.seq) return;
    tracked.current = submit.seq;
    track('search_submitted', {
      keyword_length: charLength(q),
      result_count: query.data.total ?? query.data.items.length,
    });
  }, [query.data, q, page, submit]);

  if (query.isPending) return <Spin />;
  if (query.isError) return <QueryError error={query.error} onRetry={() => void query.refetch()} />;
  const { items, has_more } = query.data;

  if (items.length === 0 && page === 1) {
    // The keyword search is itself a similarity search (pg_trgm, or ES), so "no result" already means no
    // claim is close enough; the right column guides the user to start a verification (FR-CL-2).
    return (
      <Row gutter={16}>
        <Col xs={24} md={16}>
          <Empty description="没有找到相关说法" />
        </Col>
        <Col xs={24} md={8}>
          <StartClaimEntry title={q} />
        </Col>
      </Row>
    );
  }
  return (
    <Row gutter={16}>
      <Col xs={24} md={16}>
        <Space direction="vertical" style={{ width: '100%' }}>
          <List
            dataSource={items}
            locale={{ emptyText: '这一页没有内容' }}
            renderItem={(c) => (
              <List.Item key={c.id} style={{ border: 'none', padding: '4px 0' }}>
                <div style={{ width: '100%' }}>
                  <ClaimCard claim={c} />
                </div>
              </List.Item>
            )}
          />
          <Space>
            <Button disabled={page <= 1} onClick={() => onPage(page - 1)}>
              上一页
            </Button>
            <Typography.Text type="secondary">第 {page} 页</Typography.Text>
            <Button disabled={!has_more} onClick={() => onPage(page + 1)}>
              下一页
            </Button>
          </Space>
        </Space>
      </Col>
      <Col xs={24} md={8}>
        <StartClaimEntry title={q} />
      </Col>
    </Row>
  );
}

/**
 * URL query (FR-CL-2): the server normalises the URL and matches it exactly; if nothing is bound to it, it
 * returns similar claims as candidates (lookupClaims, the same call the extension makes, FR-PL-1).
 */
function UrlResults({ url, host }: { url: string; host: string }) {
  const query = useQuery({
    queryKey: ['claims', 'lookup', url],
    queryFn: async () => {
      const domain_hash = await domainHash(host);
      return unwrap(api.POST('/api/v1/claims/lookup', { body: { url, domain_hash } }));
    },
  });

  if (query.isPending) return <Spin />;
  if (query.isError) {
    const e = asUiError(query.error);
    const down = e.code === 'NETWORK' || (e.status !== undefined && e.status >= 500);
    return (
      <QueryError
        error={down ? { ...e, message: LOOKUP_UNAVAILABLE } : e}
        onRetry={() => void query.refetch()}
      />
    );
  }
  const r = query.data;

  if (r.result_type === 'unverifiable') {
    return <Empty data-testid="lookup-unverifiable" description="暂不核实：这类页面（如商品广告）不做核实" />;
  }
  if (r.result_type === 'exact' && r.exact.length > 0) {
    return (
      <Space direction="vertical" style={{ width: '100%' }} data-testid="lookup-exact">
        <Typography.Text type="secondary">这个网址已关联的说法</Typography.Text>
        {r.exact.map((c) => (
          <ClaimCard key={c.id} claim={c} />
        ))}
      </Space>
    );
  }
  const entry = r.can_create ? <StartClaimEntry sourceUrl={url} hint="还没有人核实这个网址的内容" /> : null;
  if (r.result_type === 'related' && r.candidates.length > 0) {
    return (
      <Row gutter={16}>
        <Col xs={24} md={16}>
          <Space direction="vertical" style={{ width: '100%' }} data-testid="lookup-related">
            <Typography.Text type="secondary">可能相关（仅供参考，按标题和内容相似度排序）</Typography.Text>
            {[...r.candidates]
              .sort((a, b) => a.rank - b.rank)
              .map((c) => (
                <ClaimCard
                  key={c.claim.id}
                  claim={c.claim}
                  extra={<Tag color="gold">相似度 {Math.round(c.similarity * 100)}%</Tag>}
                />
              ))}
          </Space>
        </Col>
        <Col xs={24} md={8}>
          {entry}
        </Col>
      </Row>
    );
  }
  return (
    <Row gutter={16}>
      <Col xs={24} md={16}>
        <Empty data-testid="lookup-none" description="暂无说法" />
      </Col>
      <Col xs={24} md={8}>
        {entry}
      </Col>
    </Row>
  );
}

/**
 * Route `/search` (FR-CL-2): two boxes, keyword search and URL query. Guests can use both (FR-AC-8). The
 * current search is in the address (`?q=` or `?url=`, plus `page`), so results survive a reload and can be
 * shared.
 */
export default function SearchPage() {
  const [params, setParams] = useSearchParams();
  const q = (params.get('q') ?? '').trim();
  const url = params.get('url') ?? '';
  const page = pageParam(params.get('page'));
  const urlCheck = checkUrlInput(url);

  const [keyword, setKeyword] = useState(q);
  const [urlText, setUrlText] = useState(url);
  const [keywordError, setKeywordError] = useState<string | null>(null);
  const [urlError, setUrlError] = useState<string | null>(null);
  const [submit, setSubmit] = useState<Submit | null>(null);

  // The boxes follow the address (browser Back and Forward, a link to another search).
  useEffect(() => setKeyword(q), [q]);
  useEffect(() => setUrlText(url), [url]);

  const submitKeyword = () => {
    const k = keyword.trim();
    setUrlError(null);
    if (!k) {
      setKeywordError('请输入关键词');
      return;
    }
    if (charLength(k) > MAX_KEYWORD_LENGTH) {
      setKeywordError(`关键词最多 ${MAX_KEYWORD_LENGTH} 个字`);
      return;
    }
    setKeywordError(null);
    setSubmit((s) => ({ q: k, seq: (s?.seq ?? 0) + 1 }));
    setParams({ q: k });
  };

  const submitUrl = () => {
    setKeywordError(null);
    const check = checkUrlInput(urlText);
    if (!check.ok) {
      setUrlError(check.message);
      return;
    }
    setUrlError(null);
    setParams({ url: check.url });
  };

  return (
    <Space direction="vertical" size="large" style={{ width: '100%' }}>
      <Row gutter={16}>
        <Col xs={24} md={12}>
          <Form layout="vertical" onFinish={submitKeyword}>
            <Form.Item
              label="搜索说法"
              validateStatus={keywordError ? 'error' : undefined}
              help={keywordError ?? undefined}
            >
              <Input.Search
                aria-label="搜索说法"
                placeholder="输入关键词，例如：疫苗"
                value={keyword}
                enterButton="搜索"
                onChange={(e) => setKeyword(e.target.value)}
                onSearch={submitKeyword}
              />
            </Form.Item>
          </Form>
        </Col>
        <Col xs={24} md={12}>
          <Form layout="vertical" onFinish={submitUrl}>
            <Form.Item
              label="网址查询"
              validateStatus={urlError ? 'error' : undefined}
              help={urlError ?? undefined}
            >
              <Input.Search
                aria-label="网址查询"
                placeholder="粘贴完整网址，以 http:// 或 https:// 开头"
                value={urlText}
                enterButton="查询"
                onChange={(e) => setUrlText(e.target.value)}
                onSearch={submitUrl}
              />
            </Form.Item>
          </Form>
        </Col>
      </Row>
      {q ? (
        charLength(q) > MAX_KEYWORD_LENGTH ? (
          <Typography.Text type="danger">{`关键词最多 ${MAX_KEYWORD_LENGTH} 个字`}</Typography.Text>
        ) : (
          <KeywordResults
            q={q}
            page={page}
            submit={submit}
            onPage={(p) => setParams({ q, page: String(p) })}
          />
        )
      ) : url ? (
        urlCheck.ok ? (
          <UrlResults url={urlCheck.url} host={urlCheck.host} />
        ) : (
          // The form checks first; only a hand-edited ?url= lands here, and nothing is sent.
          <Typography.Text type="danger">{urlCheck.message}</Typography.Text>
        )
      ) : (
        <Typography.Text type="secondary">输入关键词搜索说法，或粘贴网址查看它关联的说法。</Typography.Text>
      )}
    </Space>
  );
}
