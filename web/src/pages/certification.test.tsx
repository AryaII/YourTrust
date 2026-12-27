import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { session } from '../api/client';
import { REFRESH_TOKEN_KEY, SESSION_USER_KEY } from '../auth/session';
import { USER, apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { MSG_MATERIALS_REQUIRED, MSG_SUBMITTED } from './CertificationPage';

beforeEach(resetAll);

const PATH = '/certifications/new';
const CREATE = 'POST /api/v1/certifications';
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
        object_key: `cert/${USER.id}/OBJ${n}`,
        upload_url: `https://minio.test/b/OBJ${n}`,
        method: 'PUT',
        headers: { 'Content-Type': 'application/pdf' },
        expires_in: 900,
      });
    },
    'PUT /b/OBJ1': () => new Response(null, { status: 200 }),
    'PUT /b/OBJ2': () => new Response(null, { status: 200 }),
    ...handlers,
  });
}

const created =
  (over: Record<string, unknown> = {}) =>
  () =>
    json(201, {
      id: CERT_ID,
      type: 'domain',
      domain: 'health',
      status: 'pending',
      created_at: '2026-12-24T02:00:00Z',
      ...over,
    });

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
      material_keys: [`cert/${USER.id}/OBJ1`],
      detail: '执业医师，证书编号见材料',
    });
    expect(call.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(m.calls.filter((c) => c.method === 'PUT').every((c) => c.auth === null)).toBe(true);
    expect(screen.getByTestId('certifications-sent')).toHaveTextContent('领域专业认证（健康）审核中');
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
    expect(await screen.findByTestId('certifications-sent')).toBeInTheDocument();
    localStorage.setItem(SESSION_USER_KEY, OTHER.id);
    act(() => session.syncFromStorage(SESSION_USER_KEY));
    expect(await screen.findByText('小红')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByTestId('certifications-sent')).toBeNull());
    // 小红 has no approved certification
    expect(screen.queryByTestId('certifications-own')).toBeNull();
  });
});
