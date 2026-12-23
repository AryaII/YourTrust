import { useState, useSyncExternalStore } from 'react';
import { Alert, Button, Drawer, Input, List, Popconfirm, Space, Switch, Typography } from 'antd';
import { errorText } from '../api/http';
import {
  MSG_SKIP_DUPLICATE,
  MSG_SKIP_FULL,
  MSG_SETTINGS_LOCKED,
  MSG_SKIP_INVALID,
  SKIP_MAX,
  normalizeSkipDomain,
  type PrivacySettingsStore,
  type SettingsPatch,
} from '../settings/privacy';

export const MSG_CLEARED = '已清除查询记录';
/** `auto_hint` is stored but has no effect in P0 (CI-C-007 (2)): the switch says so instead of promising a hint. */
export const MSG_AUTO_HINT_NOTE =
  '当前版本只保存这个选项，暂不生效：插件只在你打开侧边栏时读取页面并查询，不会主动提示。';

/**
 * Privacy settings (FR-PL-4): full-URL lookup, automatic hints, the skip list, 「清除查询记录」. Every text the user
 * typed is shown as plain text.
 */
export function SettingsDrawer({
  open,
  onClose,
  settings,
  signedIn,
  currentHost,
  onClear,
}: {
  open: boolean;
  onClose: () => void;
  settings: PrivacySettingsStore;
  signedIn: boolean;
  /** Host of the page in the tab, when it is known, for 「不查询当前网站」. */
  currentHost: string | null;
  onClear: () => Promise<void>;
}) {
  const s = useSyncExternalStore(settings.subscribe, settings.getState);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [input, setInput] = useState('');
  const [inputError, setInputError] = useState<string | null>(null);
  const [cleared, setCleared] = useState(false);

  const full = s.skip_domains.length >= SKIP_MAX;

  async function save(patch: SettingsPatch): Promise<boolean> {
    setSaving(true);
    setError(null);
    setCleared(false);
    const e = await settings.update(patch);
    setSaving(false);
    if (e) setError(errorText(e));
    return !e;
  }

  async function add(raw: string) {
    setInputError(null);
    if (full) {
      setInputError(MSG_SKIP_FULL);
      return;
    }
    const d = normalizeSkipDomain(raw);
    if (!d) {
      setInputError(MSG_SKIP_INVALID);
      return;
    }
    if (s.skip_domains.includes(d)) {
      setInputError(MSG_SKIP_DUPLICATE);
      return;
    }
    if (await save({ skip_domains: [...s.skip_domains, d] })) setInput('');
  }

  const currentListed = currentHost !== null && s.skip_domains.includes(currentHost);

  return (
    <Drawer title="隐私设置" open={open} onClose={onClose} width="100%" destroyOnClose>
      <Space direction="vertical" size="large" style={{ width: '100%' }}>
        <Typography.Text type="secondary">
          {signedIn
            ? '设置保存在你的账号中，登录时以账号设置为准。'
            : settings.isLocked()
              ? MSG_SETTINGS_LOCKED
              : '访客的设置只保存在本机。'}
        </Typography.Text>
        {error && <Alert type="error" showIcon message={error} />}

        <div>
          <Space style={{ width: '100%', justifyContent: 'space-between' }}>
            <Typography.Text strong>完整网址查询</Typography.Text>
            <Switch
              aria-label="完整网址查询"
              checked={s.full_url_lookup}
              loading={saving}
              onChange={(v) => void save({ full_url_lookup: v })}
            />
          </Space>
          <Typography.Paragraph type="secondary" style={{ margin: '4px 0 0' }}>
            关闭后只发送网站域名的哈希，不发送完整网址；只能按标题和正文片段查到相关说法，也不能用「就是这条」关联当前网址。
          </Typography.Paragraph>
        </div>

        <div>
          <Space style={{ width: '100%', justifyContent: 'space-between' }}>
            <Typography.Text strong>自动提示</Typography.Text>
            <Switch
              aria-label="自动提示"
              checked={s.auto_hint}
              loading={saving}
              onChange={(v) => void save({ auto_hint: v })}
            />
          </Space>
          <Typography.Paragraph type="secondary" style={{ margin: '4px 0 0' }}>
            {MSG_AUTO_HINT_NOTE}
          </Typography.Paragraph>
        </div>

        <div>
          <Typography.Text strong>
            不查询名单（{s.skip_domains.length}/{SKIP_MAX}）
          </Typography.Text>
          <Typography.Paragraph type="secondary" style={{ margin: '4px 0 8px' }}>
            名单里的网站（含其子域名）打开侧边栏时不读取页面、不发起查询。
          </Typography.Paragraph>
          {currentHost && !currentListed && (
            <Button
              size="small"
              style={{ marginBottom: 8 }}
              disabled={saving}
              onClick={() => void add(currentHost)}
            >
              不查询当前网站（{currentHost}）
            </Button>
          )}
          <Space.Compact style={{ width: '100%' }}>
            <Input
              aria-label="添加域名"
              placeholder="example.com"
              value={input}
              maxLength={2048}
              disabled={saving}
              onChange={(e) => {
                setInput(e.target.value);
                setInputError(null);
              }}
              onPressEnter={() => void add(input)}
            />
            <Button disabled={saving || !input.trim()} onClick={() => void add(input)}>
              添加
            </Button>
          </Space.Compact>
          {inputError && (
            <Typography.Text type="danger" role="alert">
              {inputError}
            </Typography.Text>
          )}
          <List
            size="small"
            locale={{ emptyText: '名单为空，所有网站都会查询' }}
            dataSource={s.skip_domains}
            renderItem={(d) => (
              <List.Item
                data-testid="skip-domain"
                actions={[
                  <Button
                    key="remove"
                    type="link"
                    size="small"
                    disabled={saving}
                    aria-label={`移除 ${d}`}
                    onClick={() => void save({ skip_domains: s.skip_domains.filter((x) => x !== d) })}
                  >
                    移除
                  </Button>,
                ]}
              >
                <Typography.Text>{d}</Typography.Text>
              </List.Item>
            )}
          />
        </div>

        <div>
          <Typography.Text strong>查询记录</Typography.Text>
          <Typography.Paragraph type="secondary" style={{ margin: '4px 0 8px' }}>
            清除本机缓存的查询结果和访客临时编号。服务端不保存查询记录。
          </Typography.Paragraph>
          <Popconfirm
            title="清除查询记录？"
            okText="清除"
            cancelText="取消"
            onConfirm={async () => {
              await onClear();
              setCleared(true);
            }}
          >
            <Button danger>清除查询记录</Button>
          </Popconfirm>
          {cleared && (
            <div style={{ marginTop: 8 }}>
              <Typography.Text type="success">{MSG_CLEARED}</Typography.Text>
            </div>
          )}
        </div>
      </Space>
    </Drawer>
  );
}
