import { useEffect, useState, type FormEvent } from 'react';
import { Link } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { Save, Send, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { api } from '../../api';
import { queryClient } from '../../query';
import { InfoTip, LinesSkeleton, PageHeading, Section, SettingRow } from '../../components/common';
import { PasswordInput } from '../../components/PasswordInput';

export default function NotifySettingsPage() {
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });

  const [enabled, setEnabled] = useState(false);
  const [botToken, setBotToken] = useState('');
  const [chatID, setChatID] = useState('');
  const [threadID, setThreadID] = useState('');
  const [apiBaseURL, setAPIBaseURL] = useState('https://api.telegram.org');
  const [batchSeconds, setBatchSeconds] = useState('15');
  const [silent, setSilent] = useState(false);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);

  const tokenConfigured = Boolean(bootstrap.data?.configured_secrets?.telegram_bot_token);
  const proxyEnabled = Boolean(bootstrap.data?.settings?.system_proxy_enabled);

  useEffect(() => {
    const s = bootstrap.data?.settings;
    if (s) {
      setEnabled(Boolean(s.telegram_enabled));
      setChatID(s.telegram_chat_id || '');
      setThreadID(s.telegram_thread_id && s.telegram_thread_id > 0 ? String(s.telegram_thread_id) : '');
      setAPIBaseURL(s.telegram_api_base_url || 'https://api.telegram.org');
      setBatchSeconds(String(s.telegram_batch_seconds ?? 15));
      setSilent(Boolean(s.telegram_silent));
    }
  }, [bootstrap.data?.settings]);

  async function save(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    try {
      const parsedThread = Number(threadID.trim());
      await api.saveSettings({
        telegram_enabled: enabled,
        telegram_chat_id: chatID.trim(),
        telegram_thread_id: Number.isFinite(parsedThread) && parsedThread > 0 ? Math.floor(parsedThread) : 0,
        telegram_api_base_url: apiBaseURL.trim() || 'https://api.telegram.org',
        telegram_batch_seconds: Math.max(1, Math.min(300, Number(batchSeconds) || 15)),
        telegram_silent: silent,
        ...(botToken.trim() ? { telegram_bot_token: botToken.trim() } : {}),
      });
      setBotToken('');
      toast.success('已保存（立即生效）');
      await queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setSaving(false);
    }
  }

  async function clearToken() {
    setSaving(true);
    try {
      await api.saveSettings({ clear_telegram_bot_token: true });
      setBotToken('');
      toast.success('已清除 Bot Token');
      await queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清除失败');
    } finally {
      setSaving(false);
    }
  }

  async function sendTest() {
    if (!chatID.trim()) {
      toast.error('请先填写 Chat ID');
      return;
    }
    if (!botToken.trim() && !tokenConfigured) {
      toast.error('请先填写 Bot Token');
      return;
    }
    setTesting(true);
    try {
      const parsedThread = Number(threadID.trim());
      await api.testTelegramNotify({
        ...(botToken.trim() ? { bot_token: botToken.trim() } : {}),
        chat_id: chatID.trim(),
        thread_id: Number.isFinite(parsedThread) && parsedThread > 0 ? Math.floor(parsedThread) : 0,
        api_base_url: apiBaseURL.trim() || 'https://api.telegram.org',
        silent,
      });
      toast.success('测试消息已发送，请在 Telegram 查看');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '发送失败');
    } finally {
      setTesting(false);
    }
  }

  if (bootstrap.isLoading) {
    return (
      <>
        <PageHeading title="消息通知" />
        <LinesSkeleton rows={5} />
      </>
    );
  }

  return (
    <>
      <PageHeading title="消息通知">
        <Badge variant={enabled && tokenConfigured && chatID.trim() ? 'secondary' : 'outline'}>
          {enabled && tokenConfigured && chatID.trim() ? '已启用' : '未启用'}
        </Badge>
      </PageHeading>

      <form onSubmit={save} className="flex flex-col gap-4">
        <Section
          id="tg-bot"
          title="Telegram Bot"
          tip="文件上传并成功生成 STRM 后，会以 HTML Rich Message 格式合并推送通知；同一部剧的多个文件（含跨季）会自动合并为一部剧。"
        >
          <SettingRow
            label="启用 Telegram 通知"
            tip="开启后仅在文件上传完成且对应 STRM 生成成功时推送。保存后立即热生效。"
          >
            <Switch checked={enabled} onCheckedChange={setEnabled} />
          </SettingRow>

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="tg-token" className="flex items-center gap-1.5">
                Bot Token
                <InfoTip content="从 @BotFather 获取。留空保留现有 Token。" />
                {tokenConfigured && (
                  <Badge variant="outline" className="ml-1 text-[10px]">已配置</Badge>
                )}
              </Label>
              <div className="flex gap-2">
                <div className="min-w-0 flex-1">
                  <PasswordInput
                    id="tg-token"
                    placeholder={tokenConfigured ? '留空保持不变' : '123456789:ABCdef...'}
                    value={botToken}
                    onChange={(e) => setBotToken(e.target.value)}
                  />
                </div>
                {tokenConfigured && (
                  <Button type="button" variant="outline" size="icon" aria-label="清除 Bot Token" onClick={() => void clearToken()}>
                    <Trash2 />
                  </Button>
                )}
              </div>
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="tg-chat-id" className="flex items-center gap-1.5">
                Chat ID
                <InfoTip content="支持个人对话、群组（通常为负数如 -100...）或频道 ID。" />
              </Label>
              <Input
                id="tg-chat-id"
                placeholder="-1001234567890"
                value={chatID}
                onChange={(e) => setChatID(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="tg-thread-id" className="flex items-center gap-1.5">
                话题 Thread ID（可选）
                <InfoTip content="发送到开启话题功能的超级群指定 Topic 时填写。" />
              </Label>
              <Input
                id="tg-thread-id"
                type="number"
                min={0}
                placeholder="留空发送到主消息流"
                value={threadID}
                onChange={(e) => setThreadID(e.target.value)}
                className="font-mono text-xs"
              />
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="tg-api-base" className="flex items-center gap-1.5">
                API 地址
                <InfoTip content="默认使用官方 https://api.telegram.org；如需反代或自建 Bot API 可修改此处。" />
              </Label>
              <Input
                id="tg-api-base"
                placeholder="https://api.telegram.org"
                value={apiBaseURL}
                onChange={(e) => setAPIBaseURL(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
          </div>
        </Section>

        <Section
          id="tg-batch"
          title="合并与发送策略"
          tip="在窗口期内完成的上传 + STRM 文件会合并为一条消息发送，连续上传时最长等待窗口期的 4 倍（最少 60 秒）强制推送一次。"
        >
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="tg-batch-sec" className="flex items-center gap-1.5">
                合并等待窗口（秒）
                <InfoTip content="范围 1~300 秒，默认 15 秒。批量上传剧集时可适当调大（如 30~60 秒）以合并更多剧集。" />
              </Label>
              <Input
                id="tg-batch-sec"
                type="number"
                min={1}
                max={300}
                value={batchSeconds}
                onChange={(e) => setBatchSeconds(e.target.value)}
              />
            </div>
          </div>

          <SettingRow
            label="静默发送"
            tip="开启后消息会正常送达，但 Telegram 客户端不会触发响铃/震动提醒。"
          >
            <Switch checked={silent} onCheckedChange={setSilent} />
          </SettingRow>

          <p className="text-muted-foreground text-xs">
            出站网络：{proxyEnabled ? '当前将使用系统代理访问 Telegram API。' : '当前为直连模式。'}
            {' '}
            <Link to="/settings/network" className="text-primary underline-offset-4 hover:underline">
              前往网络与代理设置
            </Link>
          </p>
        </Section>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" disabled={saving}>
            {saving ? <Spinner /> : <Save />}
            保存
          </Button>
          <Button type="button" variant="outline" disabled={testing} onClick={() => void sendTest()}>
            {testing ? <Spinner /> : <Send />}
            发送测试消息
          </Button>
        </div>
      </form>
    </>
  );
}
