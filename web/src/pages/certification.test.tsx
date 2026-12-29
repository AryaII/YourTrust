import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { session } from '../api/client';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY, SESSION_USER_KEY } from '../auth/session';
import { USER, apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { MSG_MATERIALS_REQUIRED, MSG_NO_APPLICATION, MSG_SUBMITTED } from './CertificationPage';

beforeEach(resetAll);

const PATH = '/certifications/new';
const CREATE = 'POST /api/v1/certifications';
const MINE = 'GET /api/v1/certifications';

type Certification = components['schemas']['Certification'];
const PRESIGN = 'POST /api/v1/uploads/presign';
const CERT_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9R01';

const ME = {
  ...USER,
  certifications: [{ type: 'real_name', domain: null }] as typeof USER.certifications,
};

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  let n = 0;
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2, ME)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [PRESIGN]: () => {
      n += 1;
      return json(200, {
        object_key: `certification/${USER.id}/OBJ${n}`,
        upload_url: `https://minio.test/b/OBJ${n}`,
        method: 'PUT',
        headers: { 'Content-Type': 'application/pdf' },
        expires_in: 900,
      });
    },
    'PUT /b/OBJ1': () => new Response(null, { status: 200 }),
    'PUT /b/OBJ2': () => new Response(null, { status: 200 }),
    // 我的申请 (CI-C-016 (6)): what this test created, for 小明 (access-2) only
    [MINE]: (c) => json(200, certPage(c.auth?.endsWith('access-2') ? stored : [])),
    ...handlers,
  });
}

/** Applications the server holds; `created` adds to it, as the server would. */
let stored: Certification[] = [];
beforeEach(() => {
  stored = [];
});

const certPage = (items: Certification[], page = 1, total = items.length) => ({
  items,
  page,
  page_size: 20,
  total,
});

const created =
  (over: Partial<Certification> = {}) =>
  () => {
    const c: Certification = {
      id: CERT_ID,
      type: 'domain',
      domain: 'health',
      status: 'pending',
      created_at: '2026-12-24T02:00:00Z',
      ...over,
    };
    stored = [c, ...stored];
    return json(201, c);
  };

async function open() {
  renderApp(PATH);
  return screen.findByTestId('certification-form');
}

function attach(form: HTMLElement, name = 'proof.pdf') {
  const f = new File(['%PDF'], name, { type: 'application/pdf' });
  fireEvent.change(form.querySelector('input[type="file"]')!, { target: { files: [f] } });
}

const submit = () => fireEvent.click(screen.getByRole('button', { name: '提交申请' }));

describe('FR-AC-2', () => {
  it('a guest gets the login prompt (trigger profile)', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp(PATH);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    expect(
      (m.to('POST', '/api/v1/events')[0]!.body as { events: { props: unknown }[] }).events[0]!.props,
    ).toEqual({
      trigger: 'profile',
    });
  });

  it('shows the three types with the hint of the chosen one, the approved certifications and what they are for', async () => {
    signedIn({});
    await open();
    for (const l of ['实名认证', '领域专业认证', '媒体从业认证'])
      expect(screen.getByText(l)).toBeInTheDocument();
    expect(screen.getByText('提交真实姓名和证件信息，由审核员核对，证件号不公开。')).toBeInTheDocument();
    expect(screen.getByTestId('certifications-own')).toHaveTextContent('实名认证：已通过');
    expect(screen.getByText('材料只给审核员看，不公开。')).toBeInTheDocument();
    fireEvent.click(screen.getByText('媒体从业认证'));
    expect(await screen.findByText('证明你在新闻机构从业，需要机构名称和在职证明。')).toBeInTheDocument();
    expect(screen.getByText('机构名称和证明材料说明（可选）')).toBeInTheDocument();
    expect(screen.queryByText('领域', { selector: 'label' })).toBeNull();
  });

  it('a domain certification: type, domain, detail and uploaded materials are sent with an Idempotency-Key', async () => {
    const m = signedIn({ [CREATE]: created() });
    const form = await open();
    fireEvent.click(screen.getByText('领域专业认证'));
    fireEvent.click(await screen.findByText('健康'));
    fireEvent.change(screen.getByRole('textbox'), { target: { value: '  执业医师，证书编号见材料  ' } });
    attach(form);
    await within(form).findByText('proof.pdf');
    submit();
    expect(await screen.findByText(MSG_SUBMITTED)).toBeInTheDocument();
    const call = m.to('POST', '/api/v1/certifications')[0]!;
    expect(call.body).toEqual({
      type: 'domain',
      domain: 'health',
      material_keys: [`certification/${USER.id}/OBJ1`],
      detail: '执业医师，证书编号见材料',
    });
    expect(call.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(m.calls.filter((c) => c.method === 'PUT').every((c) => c.auth === null)).toBe(true);
    // 我的申请 is read again from the server after the submit (CI-C-016 (6))
    await waitFor(() => expect(m.to('GET', '/api/v1/certifications')).toHaveLength(2));
    expect(await screen.findByTestId('certifications-mine')).toHaveTextContent('领域专业认证（健康）审核中');
    // the form is empty again: the next application is a new intent
    expect(within(form).queryByText('proof.pdf')).toBeNull();
  });

  it('a domain certification without a domain, or any application without material, is refused before sending', async () => {
    const m = signedIn({ [CREATE]: created() });
    await open();
    fireEvent.click(screen.getByText('领域专业认证'));
    submit();
    expect(await screen.findByText('请选择领域')).toBeInTheDocument();
    expect(await screen.findByText(MSG_MATERIALS_REQUIRED)).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(0);
    expect(m.to('POST', '/api/v1/certifications')).toHaveLength(0);
  });

  it('a retry after a network failure keeps the Idempotency-Key and does not upload again', async () => {
    let fail = true;
    const m = signedIn({
      [CREATE]: () => {
        if (fail) {
          fail = false;
          return Promise.reject(new TypeError('Failed to fetch'));
        }
        return created({ type: 'real_name', domain: null })();
      },
    });
    const form = await open();
    attach(form);
    await within(form).findByText('proof.pdf');
    submit();
    expect(await screen.findByTestId('certification-alert')).toHaveTextContent('网络连接失败');
    submit();
    expect(await screen.findByText(MSG_SUBMITTED)).toBeInTheDocument();
    const calls = m.to('POST', '/api/v1/certifications');
    expect(calls).toHaveLength(2);
    expect(calls[1]!.headers.get('Idempotency-Key')).toBe(calls[0]!.headers.get('Idempotency-Key'));
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(1);
  });

  it('a refusal shows the server message (409, e.g. an application already pending)', async () => {
    signedIn({ [CREATE]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '已有审核中的同类认证申请') });
    const form = await open();
    attach(form);
    await within(form).findByText('proof.pdf');
    submit();
    expect(await screen.findByTestId('certification-alert')).toHaveTextContent('已有审核中的同类认证申请');
    expect(screen.queryByText(MSG_SUBMITTED)).toBeNull();
  });

  describe('CI-B-030', () => {
    it('materials are uploaded with purpose certification (evidence uploads still send none: claimWrites.test)', async () => {
      const m = signedIn({ [CREATE]: created({ type: 'real_name', domain: null }) });
      const form = await open();
      attach(form);
      await within(form).findByText('proof.pdf');
      submit();
      expect(await screen.findByText(MSG_SUBMITTED)).toBeInTheDocument();
      expect(m.to('POST', '/api/v1/uploads/presign').map((c) => c.body)).toEqual([
        { filename: 'proof.pdf', mime: 'application/pdf', size_bytes: 4, purpose: 'certification' },
      ]);
    });

    it('domain is sent only for 领域专业认证: a domain chosen before switching to 实名 or 媒体 is not sent', async () => {
      const m = signedIn({ [CREATE]: created({ type: 'media', domain: null }) });
      const form = await open();
      fireEvent.click(screen.getByText('领域专业认证'));
      fireEvent.click(await screen.findByText('健康'));
      fireEvent.click(screen.getByText('媒体从业认证'));
      attach(form);
      await within(form).findByText('proof.pdf');
      submit();
      expect(await screen.findByText(MSG_SUBMITTED)).toBeInTheDocument();
      const body = m.to('POST', '/api/v1/certifications')[0]!.body as Record<string, unknown>;
      expect(body.type).toBe('media');
      expect(body).not.toHaveProperty('domain');
    });

    it('409 CERTIFICATION_EXISTS: the message beside the form, what was typed stays, 我的申请 is read again', async () => {
      const m = signedIn({
        [CREATE]: () => apiError(409, 'CERTIFICATION_EXISTS', '你已有相同的认证申请或认证'),
      });
      const form = await open();
      fireEvent.click(screen.getByText('领域专业认证'));
      fireEvent.click(await screen.findByText('健康'));
      fireEvent.change(screen.getByRole('textbox'), { target: { value: '执业医师' } });
      attach(form);
      await within(form).findByText('proof.pdf');
      await waitFor(() => expect(m.to('GET', '/api/v1/certifications')).toHaveLength(1));
      submit();
      expect(await screen.findByTestId('certification-alert')).toHaveTextContent(
        '你已有相同的认证申请或认证',
      );
      expect(screen.queryByText(MSG_SUBMITTED)).toBeNull();
      expect(screen.getByRole('textbox')).toHaveValue('执业医师');
      expect(within(form).getByText('proof.pdf')).toBeInTheDocument();
      expect(screen.getByRole('radio', { name: '健康' })).toBeChecked();
      await waitFor(() => expect(m.to('GET', '/api/v1/certifications')).toHaveLength(2));
      // a second press sends the same intent again without uploading again
      submit();
      await waitFor(() => expect(m.to('POST', '/api/v1/certifications')).toHaveLength(2));
      expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(1);
    });

    it('a 400 marks the field the server names (domain), with no alert', async () => {
      signedIn({
        [CREATE]: () =>
          json(400, {
            code: 'VALIDATION_FAILED',
            message: '填写的内容不符合要求',
            request_id: 'r1',
            details: { fields: [{ field: 'domain', message: '该领域暂不受理认证' }] },
          }),
      });
      const form = await open();
      fireEvent.click(screen.getByText('领域专业认证'));
      fireEvent.click(await screen.findByText('健康'));
      attach(form);
      await within(form).findByText('proof.pdf');
      submit();
      expect(await within(form).findByText('该领域暂不受理认证')).toBeInTheDocument();
      expect(screen.queryByTestId('certification-alert')).toBeNull();
      expect(within(form).getByText('proof.pdf')).toBeInTheDocument();
    });

    it('a 400 naming domain for a type without that field goes to the alert instead of being lost', async () => {
      signedIn({
        [CREATE]: () =>
          json(400, {
            code: 'VALIDATION_FAILED',
            message: '填写的内容不符合要求',
            request_id: 'r1',
            details: { fields: [{ field: 'domain', message: '只有领域专业认证需要填写领域' }] },
          }),
      });
      const form = await open();
      attach(form);
      await within(form).findByText('proof.pdf');
      submit();
      expect(await screen.findByTestId('certification-alert')).toHaveTextContent(
        '只有领域专业认证需要填写领域',
      );
    });
  });

  it('a 400 on material_keys marks the files failed with the server message', async () => {
    signedIn({
      [CREATE]: () =>
        json(400, {
          code: 'VALIDATION_FAILED',
          message: '材料无效',
          request_id: 'r1',
          details: { fields: [{ field: 'material_keys', message: '材料已过期，请重新上传' }] },
        }),
    });
    const form = await open();
    attach(form);
    await within(form).findByText('proof.pdf');
    submit();
    expect(await within(form).findAllByText(/材料已过期，请重新上传/)).not.toHaveLength(0);
  });
});

describe('FR-AC-2 negative cases (review of the 2026-12-28 batch)', () => {
  it('a double click sends one application; the next application after a success gets a new Idempotency-Key', async () => {
    const m = signedIn({ [CREATE]: created({ type: 'real_name', domain: null }) });
    const form = await open();
    attach(form);
    await within(form).findByText('proof.pdf');
    submit();
    submit();
    expect(await screen.findByText(MSG_SUBMITTED)).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/certifications')).toHaveLength(1);
    attach(form, 'second.pdf');
    await within(form).findByText('second.pdf');
    submit();
    await waitFor(() => expect(m.to('POST', '/api/v1/certifications')).toHaveLength(2));
    const [a, b] = m.to('POST', '/api/v1/certifications');
    expect(b!.headers.get('Idempotency-Key')).not.toBe(a!.headers.get('Idempotency-Key'));
  });

  it('an account switch in another tab starts the page afresh: nothing of the previous user is left', async () => {
    const OTHER = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };
    signedIn({
      'POST /api/v1/auth/refresh': [() => json(200, tokenPair(2, ME)), () => json(200, tokenPair(3, OTHER))],
      [CREATE]: created({ type: 'real_name', domain: null }),
    });
    const form = await open();
    attach(form);
    await within(form).findByText('proof.pdf');
    submit();
    expect(await screen.findByTestId('certifications-mine')).toBeInTheDocument();
    localStorage.setItem(SESSION_USER_KEY, OTHER.id);
    act(() => session.syncFromStorage(SESSION_USER_KEY));
    expect(await screen.findByText('小红')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByTestId('certifications-mine')).toBeNull());
    // 小红 has no approved certification
    expect(screen.queryByTestId('certifications-own')).toBeNull();
  });

  describe('我的申请 (listMyCertifications, CI-C-016 (6))', () => {
    const cert = (n: number, over: Partial<Certification> = {}): Certification => ({
      id: `01HZ8K3M5Q7R9T1V3X5Z7B9R${String(n).padStart(2, '0')}`,
      type: 'real_name',
      domain: null,
      status: 'pending',
      created_at: '2026-12-24T02:00:00Z',
      ...over,
    });

    it('lists every application in every status as the server sends it, newest first', async () => {
      stored = [
        cert(3, { type: 'media' }),
        cert(2, { type: 'domain', domain: 'rule_of_law', status: 'rejected' }),
        cert(1, { status: 'approved', created_at: '2026-12-20T01:00:00Z' }),
      ];
      const m = signedIn({});
      await open();
      const rows = await screen.findAllByTestId('certification-row');
      expect(rows.map((r) => r.textContent)).toEqual([
        '媒体从业认证审核中2026/12/24 10:00',
        '领域专业认证（法治）未通过2026/12/24 10:00',
        '实名认证已通过2026/12/20 09:00',
      ]);
      const q = m.to('GET', '/api/v1/certifications')[0]!.query;
      expect(q.get('page')).toBe('1');
      expect(q.get('page_size')).toBe('20');
    });

    it('none yet: 还没有提交过申请', async () => {
      signedIn({});
      await open();
      expect(await screen.findByText(MSG_NO_APPLICATION)).toBeInTheDocument();
    });

    it('more than one page (total): 「加载更多」 asks for page 2', async () => {
      const m = signedIn({
        [MINE]: (c) =>
          c.query.get('page') === '2'
            ? json(200, certPage([cert(21)], 2, 21))
            : json(
                200,
                certPage(
                  Array.from({ length: 20 }, (_, i) => cert(i + 1)),
                  1,
                  21,
                ),
              ),
      });
      await open();
      expect(await screen.findAllByTestId('certification-row')).toHaveLength(20);
      fireEvent.click(screen.getByRole('button', { name: '加载更多' }));
      await waitFor(() => expect(screen.getAllByTestId('certification-row')).toHaveLength(21));
      expect(screen.queryByRole('button', { name: '加载更多' })).toBeNull();
      expect(m.to('GET', '/api/v1/certifications').map((c) => c.query.get('page'))).toEqual(['1', '2']);
    });

    it('a failed read has a retry; the form still works', async () => {
      let up = false;
      signedIn({
        [MINE]: () =>
          up ? json(200, certPage([cert(1)])) : apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
      });
      await open();
      const err = await screen.findByTestId('query-error', {}, { timeout: 4000 });
      expect(err).toHaveTextContent('服务暂时不可用');
      expect(screen.getByRole('button', { name: '提交申请' })).toBeEnabled();
      up = true;
      fireEvent.click(within(err).getByRole('button'));
      expect(await screen.findAllByTestId('certification-row')).toHaveLength(1);
    });
  });
});
