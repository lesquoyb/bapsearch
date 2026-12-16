import { getContext, setContext } from 'svelte';

const key = Symbol('interface language');

export const provideI18n = (i18n) => setContext(key, i18n);
export const useI18n = () => getContext(key);
