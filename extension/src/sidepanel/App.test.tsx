import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import App from './App';

describe('side panel', () => {
  it('reads the page only after the user presses the button', async () => {
    const read = vi.fn(async () => ({
      url: 'https://www.example.com/a?utm_source=x',
      title: '示例',
      snippet: '正文',
    }));
    render(<App read={read} />);
    expect(read).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: /读取当前页面/ }));
    expect(await screen.findByText('https://example.com/a')).toBeInTheDocument();
    expect(read).toHaveBeenCalledTimes(1);
  });

  it('shows an error when the page cannot be read', async () => {
    render(<App read={() => Promise.reject(new Error('x'))} />);
    fireEvent.click(screen.getByRole('button', { name: /读取当前页面/ }));
    expect(await screen.findByText('无法读取当前页面')).toBeInTheDocument();
  });
});
