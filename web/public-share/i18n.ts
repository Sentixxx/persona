import en from "../src/i18n/locales/en/public-share.json";
import zh from "../src/i18n/locales/zh-Hans/public-share.json";
import ja from "../src/i18n/locales/ja/public-share.json";

const catalogs = { en, "zh-Hans": zh, ja };
export type PublicKey = `public-share.${keyof typeof en}`;
export type Translator = (key: PublicKey) => string;

export function createTranslator(lang: keyof typeof catalogs): Translator {
  return (key) => catalogs[lang][key.slice("public-share.".length) as keyof typeof en];
}
