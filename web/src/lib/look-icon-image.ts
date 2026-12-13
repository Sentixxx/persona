import type { PersonaInfo } from "./persona";
import { avatarFile, personaFileURL } from "./persona-media";
import { signURL } from "./url-sign";

const SIDE = 128;

async function renderIcon(info: PersonaInfo, dark: boolean): Promise<string> {
  const file = avatarFile(info.manifest, SIDE, dark);
  const src = file && await signURL(personaFileURL(info, file));
  if (!src) throw new Error("no avatar");
  const image = new Image();
  await new Promise<void>((resolve, reject) => {
    image.onload = () => resolve();
    image.onerror = () => reject(new Error("icon"));
    image.src = src;
  });
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = SIDE;
  const context = canvas.getContext("2d");
  if (!context) throw new Error("canvas");
  context.drawImage(image, 0, 0, SIDE, SIDE);
  return canvas.toDataURL("image/png");
}

export function makeLookIcon(info: PersonaInfo) {
  return Promise.all([renderIcon(info, false), renderIcon(info, true)]);
}
