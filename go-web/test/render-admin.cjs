const {execFileSync} = require('node:child_process');
const path = require('node:path');
const cache = new Map();

module.exports = function renderAdmin(page, locale, profile = 'managed') {
    const key = [page, locale, profile].join('/');
    if (!cache.has(key)) {
        cache.set(key, execFileSync('go', ['run', 'test/testdata/render-admin.go', page, locale, profile], {
            cwd: path.resolve(__dirname, '..'), encoding: 'utf8'
        }));
    }
    return cache.get(key);
};
