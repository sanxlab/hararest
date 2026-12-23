/** @type {import('ts-jest').JestConfigWithTsJest} */
module.exports = {
    preset: 'ts-jest',
    transform: {
        '^.+\\.tsx?$': ['ts-jest', { tsconfig: 'tsconfig.test.json' }],
        '^.+\\.js$': '<rootDir>/jest.esm-transform.js',
    },
    transformIgnorePatterns: [
        '/node_modules/(?!(css-what|dom-serializer|domelementtype|domhandler|domutils-patched|entities|htmlparser2|parse5[^/]*)/)',
    ],
    testEnvironment: 'node',
    roots: ['<rootDir>/src'],
    testMatch: ['**/__tests__/**/*.test.ts'],
    moduleNameMapper: {
        '^dns/promises$': '<rootDir>/src/__mocks__/dns-promises.ts'
    },
    clearMocks: true,
};
