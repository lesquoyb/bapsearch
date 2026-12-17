<script>
  import { onMount } from 'svelte';
  import { useI18n } from '../lib/i18n-context.js';
  import { createMCPToken, readMCPToken, revokeMCPToken } from '../lib/mcp-token.js';

  const i18n = useI18n();
  const { t } = i18n;
  const endpoint = new URL('/mcp', location.origin).href;
  let account = $state(null);
  let loading = $state(true);
  let action = $state('');
  let secret = $state('');
  let error = $state('');
  let notice = $state('');
  const issuedDate = $derived(account?.issued_at
    ? new Intl.DateTimeFormat(i18n.locale, { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(account.issued_at))
    : '');

  onMount(() => { void load(); });

  async function load() {
    loading = true;
    error = '';
    try {
      account = await readMCPToken();
    } catch {
      error = 'mcpLoadFailed';
    } finally {
      loading = false;
    }
  }

  async function create() {
    action = 'create';
    error = '';
    notice = '';
    try {
      const { token, ...status } = await createMCPToken();
      account = status;
      secret = token;
    } catch (e) {
      if (e.message === '409') {
        await load();
        if (!error) error = 'mcpAlreadyIssued';
      } else {
        error = 'mcpCreateFailed';
      }
    } finally {
      action = '';
    }
  }

  async function revoke() {
    action = 'revoke';
    error = '';
    notice = '';
    try {
      await revokeMCPToken();
      account = { available: true };
      secret = '';
      notice = 'mcpRevoked';
    } catch {
      error = 'mcpRevokeFailed';
    } finally {
      action = '';
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(secret);
      error = '';
      notice = 'mcpCopied';
    } catch {
      error = 'mcpCopyFailed';
    }
  }
</script>

<section class="admin-page mcp-access" aria-labelledby="mcp-title">
  <h1 id="mcp-title">{t('mcpAccess')}</h1>
  {#if loading}<p role="status">{t('mcpLoading')}</p>{/if}
  {#if account?.available}
    <div class="admin-form">
      <header>
        <h2>{t('mcpPersonalToken')}</h2>
        <p>{t('mcpTokenDescription')}</p>
      </header>
      {#if issuedDate}
        <div class="admin-field">
          <strong>{t('mcpActiveToken')}</strong>
          <p>{t('mcpIssuedAt', { date: issuedDate })}</p>
          {#if secret}
            <label for="mcp-secret">{t('mcpSaveSecret')}</label>
            <div class="mcp-secret">
              <input id="mcp-secret" value={secret} readonly spellcheck="false" autocomplete="off" />
              <button type="button" onclick={copy}>{t('mcpCopyToken')}</button>
            </div>
          {/if}
        </div>
        <div class="admin-actions">
          <button type="button" onclick={revoke} disabled={!!action}>{t(action === 'revoke' ? 'mcpRevoking' : 'mcpRevoke')}</button>
        </div>
      {:else}
        <div class="admin-actions">
          <button class="search-submit" type="button" onclick={create} disabled={!!action}>{t(action === 'create' ? 'mcpCreating' : 'mcpCreate')}</button>
        </div>
      {/if}
    </div>
    <div class="admin-form">
      <header>
        <h2>{t('mcpConnect')}</h2>
        <p>{t('mcpConnectHelp')}</p>
      </header>
      <dl class="mcp-connection">
        <dt>{t('mcpServerURL')}</dt><dd><code>{endpoint}</code></dd>
        <dt>{t('mcpHeader')}</dt><dd><code>Authorization: Bearer &lt;token&gt;</code></dd>
      </dl>
    </div>
  {:else if account}
    <p>{t('mcpAccountRequired')}</p>
  {/if}
  {#if notice}<p class="mcp-notice" role="status">{t(notice)}</p>{/if}
  {#if error}<p class="error" role="alert">{t(error)}</p>{/if}
  {#if error === 'mcpLoadFailed'}<button type="button" class="link" onclick={load}>{t('adminRetry')}</button>{/if}
</section>
