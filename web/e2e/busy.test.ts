import { render, screen } from '@testing-library/react';
import { Button } from 'antd';
import { createElement as h } from 'react';
import { describe, expect, it } from 'vitest';
import { BUSY_PREFIX, buttonName } from './support';

/**
 * Host run of 2027-01-01 23:44 (owner, item 1): `claim.spec.ts:49` did not find the 喜欢 button for 5 s right after
 * clicking it, and `createClaimThroughPage` could not find 「发起」 for 20 s. Both look a button up by its exact
 * accessible name right after a click that makes it busy. This checks, under jsdom with the real Ant Design
 * `Button`, what a busy button's accessible name is, and that the helpers' names find it busy or not.
 */
describe('e2e button names while a button is busy', () => {
  it('a loading Ant Design button has the spinner label in its name, so an exact name misses it', () => {
    render(h('div', null, h(Button, { loading: true }, '喜欢'), h(Button, null, '不喜欢')));
    // What the specs used before: the busy button is not found at all.
    expect(screen.queryAllByRole('button', { name: /^喜\s*欢$/ })).toHaveLength(0);
    // Its name is the icon's aria-label followed by the label (Ant Design spaces a two-character label).
    expect(screen.getByRole('button', { name: /^loading\s*喜\s*欢$/ })).toBeTruthy();
  });

  it('buttonName finds the button busy and idle, and only that button', () => {
    const { rerender } = render(
      h('div', null, h(Button, { loading: true }, '喜欢'), h(Button, null, '不喜欢')),
    );
    expect(screen.getAllByRole('button', { name: buttonName('喜欢') })).toHaveLength(1);
    rerender(h('div', null, h(Button, null, '喜欢'), h(Button, { loading: true }, '不喜欢')));
    expect(screen.getAllByRole('button', { name: buttonName('喜欢') })).toHaveLength(1);
    expect(screen.getAllByRole('button', { name: buttonName('不喜欢') })).toHaveLength(1);
    // 可信 does not match 部分可信 or 不可信, busy or not.
    rerender(
      h(
        'div',
        null,
        h(Button, { loading: true }, '部分可信'),
        h(Button, { loading: true }, '不可信'),
        h(Button, null, '可信'),
      ),
    );
    expect(screen.getAllByRole('button', { name: buttonName('可信') })).toHaveLength(1);
  });

  it('the submit button of 发起核实 is found while the page checks and creates (autoInsertSpace off)', () => {
    const submit = new RegExp(`^${BUSY_PREFIX}(仍然)?发起$`);
    const { rerender } = render(h(Button, { autoInsertSpace: false, loading: true }, '发起'));
    expect(screen.queryAllByRole('button', { name: /^(仍然)?发起$/ })).toHaveLength(0);
    expect(screen.getAllByRole('button', { name: submit })).toHaveLength(1);
    rerender(h(Button, { autoInsertSpace: false, loading: true }, '仍然发起'));
    expect(screen.getAllByRole('button', { name: submit })).toHaveLength(1);
    rerender(h(Button, { autoInsertSpace: false }, '发起'));
    expect(screen.getAllByRole('button', { name: submit })).toHaveLength(1);
  });
});
