<script>
  import { onMount } from 'svelte';
  import { useI18n } from '../lib/i18n-context.js';
  import { listModels } from '../lib/run.svelte.js';
  import RerankerAdmin from './RerankerAdmin.svelte';

  const { t } = useI18n();
  const settingsURL = '/api/admin/generation';
  let settings = $state(null);
  let model = $state('');
  let effort = $state('');
  let models = $state([]);
  let loading = $state(true);
  let modelsLoading = $state(false);
  let modelsUnavailable = $state(false);
  let saving = $state(false);
  let error = $state('');
  let saved = $state(false);
  const changed = $derived(settings && (model !== settings.model || effort !== settings.reasoning_effort));
  const availableModels = $derived(models.filter((option) => option.id !== settings?.configured_model));

  onMount(() => { void load(); });

  function apply(next) {
    settings = next;
    model = next.model;
    effort = next.reasoning_effort;
  }

  async function load() {
    loading = true;
    error = '';
    try {
      const response = await fetch(settingsURL);
      if (!response.ok) {
        error = response.status === 403 ? 'adminDenied' : 'adminLoadFailed';
        return;
      }
      apply(await response.json());
      void refreshModels();
    } catch {
      error = 'adminLoadFailed';
    } finally {
      loading = false;
    }
  }

  async function refreshModels() {
    modelsLoading = true;
    modelsUnavailable = false;
    try {
      const catalog = await listModels();
      models = catalog.models;
      modelsUnavailable = !catalog.available;
    } catch {
      modelsUnavailable = true;
    } finally {
      modelsLoading = false;
    }
  }

  async function save(event) {
    event.preventDefault();
    if (!changed || saving) return;
    saving = true;
    error = '';
    saved = false;
    try {
      const response = await fetch(settingsURL, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ model, reasoning_effort: effort }),
      });
      if (!response.ok) {
        if (response.status === 403) error = 'adminDenied';
        else if (response.status === 400) error = 'adminInvalidSettings';
        else if (response.status === 502) error = 'adminCatalogFailed';
        else error = 'adminSaveFailed';
        return;
      }
      apply(await response.json());
      saved = true;
    } catch {
      error = 'adminSaveFailed';
    } finally {
      saving = false;
    }
  }
</script>

<section class="admin-page" aria-labelledby="admin-title">
  <h1 id="admin-title">{t('administration')}</h1>
  {#if loading}<p role="status">{t('adminLoading')}</p>{/if}
  {#if settings}
    <form class="admin-form" onsubmit={save} onchange={() => { saved = false; error = ''; }}>
      <header>
        <h2>{t('adminGeneration')}</h2>
        <p>{t('adminGenerationDescription')}</p>
      </header>
      <div class="admin-field">
        <label for="admin-model">{t('adminDefaultModel')}</label>
        <select id="admin-model" bind:value={model} disabled={saving}>
          <option value="">{t('adminDeploymentWithValue', { value: settings.configured_model })}</option>
          {#if settings.model && !availableModels.some((option) => option.id === settings.model)}
            <option value={settings.model}>{settings.model}</option>
          {/if}
          {#each availableModels as option (option.id)}
            <option value={option.id}>{option.name || option.id}</option>
          {/each}
        </select>
        {#if modelsLoading}
          <p role="status">{t('modelsLoading')}</p>
        {:else if modelsUnavailable}
          <p role="status">{t('adminModelsUnavailable')}</p>
          <button type="button" class="link" onclick={refreshModels}>{t('adminRetry')}</button>
        {/if}
      </div>
      <div class="admin-field">
        <label for="admin-effort">{t('adminEffort')}</label>
        <select id="admin-effort" bind:value={effort} disabled={saving} aria-describedby="admin-effort-help">
          <option value="">{settings.configured_effort ? t('adminDeploymentWithValue', { value: settings.configured_effort }) : t('adminDeploymentSetting')}</option>
          {#each settings.efforts as option (option)}
            <option value={option}>{t(`adminEffort.${option}`)}</option>
          {/each}
        </select>
        <p id="admin-effort-help">{t('adminEffortHelp')}</p>
      </div>
      <div class="admin-actions">
        <button type="submit" class="search-submit" disabled={!changed || saving}>{t(saving ? 'adminSaving' : 'adminSave')}</button>
        {#if saved}<span role="status">{t('adminSaved')}</span>{/if}
      </div>
    </form>
    <RerankerAdmin />
  {/if}
  {#if error}<p class="error" role="alert">{t(error)}</p>{/if}
  {#if error === 'adminLoadFailed'}<button type="button" class="link" onclick={load}>{t('adminRetry')}</button>{/if}
</section>
