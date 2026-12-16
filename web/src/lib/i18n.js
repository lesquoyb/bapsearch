import en from './locales/en.js';
import fr from './locales/fr.js';

export const defaultLocale = 'en';
const languages = {
  en: { name: 'English', messages: en },
  fr: { name: 'Français', messages: fr },
};
export const locales = Object.freeze(Object.fromEntries(
  Object.entries(languages).map(([code, language]) => [code, language.name]),
));
const pluralRules = Object.fromEntries(Object.keys(locales).map((locale) => [locale, new Intl.PluralRules(locale)]));

export function normalizeLocale(value) {
  return Object.hasOwn(locales, value) ? value : defaultLocale;
}

export function translate(locale, key, values = {}) {
  const active = normalizeLocale(locale);
  const language = Object.hasOwn(languages[active].messages, key) ? active : defaultLocale;
  const { messages } = languages[language];
  if (!Object.hasOwn(messages, key)) return undefined;
  const message = messages[key];
  const template = typeof message === 'string'
    ? message
    : message[pluralRules[language].select(values.count)] ?? message.other;
  return template.replace(/\{(\w+)\}/g, (token, name) => values[name] ?? token);
}
