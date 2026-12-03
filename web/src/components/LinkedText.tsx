import { Fragment } from "react";
import { Link } from "@carbon/react";
import { Launch } from "@carbon/icons-react";

/** An https address in a text, up to a space or the end of the text. */
const ADDRESS = /(https:\/\/[^\s]+)/;

/**
 * A text of a pack, such as its description, with each https address as a link that opens
 * in a new tab: the description of Posit Connect on a VM names where a person requests a
 * trial licence.
 */
export function LinkedText({ text }: { text: string }) {
  return (
    <>
      {text.split(ADDRESS).map((part, index) => ADDRESS.test(part) ? (
        <Link key={index} href={part} target="_blank" rel="noreferrer" renderIcon={Launch}
          inline>
          {part}
        </Link>
      ) : <Fragment key={index}>{part}</Fragment>)}
    </>
  );
}
