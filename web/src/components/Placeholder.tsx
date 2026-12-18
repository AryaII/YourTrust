import { Result } from 'antd';

/** Temporary body for pages that are not built yet. */
export function Placeholder({ title, route }: { title: string; route: string }) {
  return <Result status="info" title={title} subTitle={`页面建设中（${route}）`} />;
}
