import { Button, Space, Typography, Upload, type UploadFile } from 'antd';
import { MATERIAL_MAX_COUNT, MATERIAL_MIMES } from '../lib/evidenceRules';
import { UPLOAD_FAILED_MESSAGE } from '../lib/upload';

/**
 * The file picker of a material field; a direct child of its `Form.Item` (`valuePropName="fileList"`). Files
 * are uploaded on submit, not when chosen. A failed file shows its message with 重试 and 移除.
 */
export function MaterialPicker({
  fileList,
  onChange,
  onRetry,
  disabled = false,
}: {
  /** While the form submits or a retry runs: the list cannot change under it. */
  disabled?: boolean;
  fileList?: UploadFile[];
  onChange?: (info: { fileList: UploadFile[] }) => void;
  onRetry: (uid: string) => void;
}) {
  return (
    <Upload
      accept={MATERIAL_MIMES.join(',')}
      multiple
      maxCount={MATERIAL_MAX_COUNT}
      beforeUpload={() => false}
      fileList={fileList}
      onChange={onChange}
      disabled={disabled}
      itemRender={(node, file, _list, actions) =>
        file.status !== 'error' ? (
          node
        ) : (
          <div data-testid="material-failed">
            {node}
            <Space size={4} wrap>
              <Typography.Text type="danger">
                {file.name}：{String(file.response ?? UPLOAD_FAILED_MESSAGE)}
              </Typography.Text>
              <Button size="small" type="link" disabled={disabled} onClick={() => onRetry(file.uid)}>
                重试
              </Button>
              <Button size="small" type="link" danger disabled={disabled} onClick={actions.remove}>
                移除
              </Button>
            </Space>
          </div>
        )
      }
    >
      <Button disabled={disabled}>选择文件</Button>
    </Upload>
  );
}
