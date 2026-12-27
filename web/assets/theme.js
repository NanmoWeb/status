/* 主题初始化：在首次绘制前定好 data-theme，避免深色模式刷新时闪白屏。
   读取本地选择（与主站共用 ginkgo_theme 键），未选择时跟随系统。 */
(function () {
  var KEY = 'ginkgo_theme';
  var root = document.documentElement;
  var saved = null;
  try {
    saved = localStorage.getItem(KEY);
  } catch (e) {}
  var dark = saved === 'dark' || (saved !== 'light' &&
    window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
  root.dataset.theme = dark ? 'dark' : 'light';

  var ICONS = {
    sun: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="4"/>' +
      '<path d="M12 2v2m0 16v2M4.93 4.93l1.41 1.41m11.32 11.32 1.41 1.41M2 12h2m16 0h2M4.93 19.07l1.41-1.41m11.32-11.32 1.41-1.41"/></svg>',
    moon: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>'
  };

  window.nanmoTheme = {
    icon: function () {
      return root.dataset.theme === 'dark' ? ICONS.sun : ICONS.moon;
    },
    toggle: function () {
      var next = root.dataset.theme === 'dark' ? 'light' : 'dark';
      root.dataset.theme = next;
      try {
        localStorage.setItem(KEY, next);
      } catch (e) {}
      return next;
    },
    current: function () {
      return root.dataset.theme;
    }
  };
})();
