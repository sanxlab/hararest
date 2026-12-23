// domutils 4 stopped re-exporting domhandler's node checks, but cheerio-select
// and css-select 5 (both used by cheerio 1.2) still call them, e.g. isTag.
// Delete this package once cheerio itself depends on a patched domutils.
export * from 'domutils-patched';
export { hasChildren, isCDATA, isComment, isDocument, isTag, isText } from 'domhandler';
