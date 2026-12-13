import { forwardRef, type ComponentPropsWithoutRef } from "react";
import { useSignedURL } from "../lib/url-sign";

export default forwardRef<HTMLImageElement, ComponentPropsWithoutRef<"img"> & { src: string }>(
  function SignedHubImg({ src, alt, ...rest }, ref) {
    const signed = useSignedURL(src);
    return <img ref={ref} src={signed} alt={signed ? alt : ""} {...rest} />;
  },
);
