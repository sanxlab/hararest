// Jest cannot require() ES modules the way Node 22 does, so the ESM-only
// packages under cheerio are converted to CommonJS for the tests.
const ts = require('typescript');

module.exports = {
    process(source, fileName) {
        const { outputText } = ts.transpileModule(source, {
            fileName,
            compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022, allowJs: true },
        });
        return { code: outputText };
    },
};
