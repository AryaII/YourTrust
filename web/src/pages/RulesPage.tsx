import type { MouseEvent } from 'react';
import { useEffect } from 'react';
import { Col, Row, Typography, theme } from 'antd';
import { useLocation, useNavigate } from 'react-router-dom';
import { RULES_INTRO, RULES_TITLE, RULE_CHAPTERS, rulesCountText } from '../lib/rules';

/** Scrolls to a chapter; jsdom has no `scrollIntoView`, so it is called only where it exists. */
function scrollTo(id: string) {
  const el = document.getElementById(id);
  if (el && typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'start' });
}

/**
 * Route `/rules`, 社区规则 (readable by guests), laid out as `docs/prototype/Rules.dc.html`: the table of contents on
 * the left (「共 13 章 52 条」 and one link per chapter), the text on the right (the title, the intro line, each
 * chapter with its numbered items, and the table of chapter 10). Static text from `src/lib/rules.ts`; no request.
 * The links are real anchors (`#ch8`), so an address with a chapter opens at it; a plain click scrolls there.
 */
export default function RulesPage() {
  const { token } = theme.useToken();
  const { hash } = useLocation();
  const navigate = useNavigate();

  useEffect(() => {
    if (hash) scrollTo(decodeURIComponent(hash.slice(1)));
  }, [hash]);

  const onLink = (id: string) => (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate({ hash: id }, { replace: true });
    scrollTo(id);
  };
  const cell = {
    border: `${token.lineWidth}px ${token.lineType} ${token.colorBorder}`,
    padding: `${token.paddingXXS + 2}px ${token.paddingSM - 2}px`,
    textAlign: 'left',
  } as const;

  return (
    <Row gutter={40} wrap>
      <Col xs={24} md={7} lg={6}>
        <nav
          aria-label="目录"
          data-testid="rules-toc"
          style={{ position: 'sticky', top: token.margin, display: 'flex', flexDirection: 'column' }}
        >
          <Typography.Text strong style={{ fontSize: token.fontSizeLG }}>
            {RULES_TITLE}
          </Typography.Text>
          <Typography.Text
            type="secondary"
            style={{ fontSize: token.fontSizeSM, marginBottom: token.marginXS }}
            data-testid="rules-count"
          >
            {rulesCountText()}
          </Typography.Text>
          {RULE_CHAPTERS.map((c) => (
            <a
              key={c.id}
              href={`#${c.id}`}
              onClick={onLink(c.id)}
              style={{ display: 'block', padding: `${token.paddingXXS + 2}px 0` }}
            >
              {c.title}
            </a>
          ))}
        </nav>
      </Col>
      <Col xs={24} md={17} lg={18}>
        {/* An article, not a <main>: the layout's content area is the page's <main> already. */}
        <article data-testid="rules">
          <Typography.Title level={1} style={{ margin: 0, marginBottom: 6, fontSize: 28 }}>
            {RULES_TITLE}
          </Typography.Title>
          <Typography.Paragraph type="secondary" style={{ marginBottom: 18 }}>
            {RULES_INTRO}
          </Typography.Paragraph>
          {RULE_CHAPTERS.map((c) => (
            <section key={c.id} id={c.id} data-testid="rules-chapter" style={{ marginBottom: 22 }}>
              <Typography.Title level={2} style={{ margin: 0, marginBottom: 6, fontSize: 20 }}>
                {c.title}
              </Typography.Title>
              <ol start={c.start} style={{ margin: 0, paddingLeft: 32 }}>
                {c.items.map((text, i) => (
                  <li key={i} value={c.start + i} style={{ margin: '6px 0' }} data-testid="rules-item">
                    {text}
                  </li>
                ))}
              </ol>
              {c.table && (
                <table style={{ borderCollapse: 'collapse', margin: `${token.marginXS}px 0` }}>
                  <thead>
                    <tr>
                      {c.table.head.map((h) => (
                        <th key={h} style={{ ...cell, background: token.colorFillAlter }}>
                          {h}
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {c.table.rows.map(([kind, action]) => (
                      <tr key={kind}>
                        <td style={cell}>{kind}</td>
                        <td style={cell}>{action}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </section>
          ))}
        </article>
      </Col>
    </Row>
  );
}
