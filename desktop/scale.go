package main

import "runtime"

// scaleRepaintScript 返回注入面板页面的脚本：窗口跨到缩放比例不同的显示器后强制整页重绘一次。
//
// Linux/Wayland 下 WebKitGTK 只更新页面的 devicePixelRatio，不会重绘已有的绘制图层，
// 静态内容会消失或错位，只有随后变化的区域能恢复（见面板的动态文本）。其他平台的
// WebView 都能正确处理缩放变化，不注入。
//
// 做法是给根元素加两帧 transform（纯三维位移，无视觉变化）：这会让根元素重建图层并使
// 整页在新缩放下重绘。display 切换或 zoom 的做法同样有效，但会改变布局、重置滚动位置。
func scaleRepaintScript() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return `
if (window.matchMedia) {
	var repaintingScale = false;
	var repaintPage = function () {
		if (repaintingScale) return;
		repaintingScale = true;
		var root = document.documentElement;
		root.style.transform = 'translateZ(0)';
		requestAnimationFrame(function () {
			requestAnimationFrame(function () {
				root.style.transform = '';
				repaintingScale = false;
			});
		});
	};
	var watchScale = function () {
		var query = window.matchMedia('(resolution: ' + window.devicePixelRatio + 'dppx)');
		if (!query.matches) {
			// 少数奇异分数缩放下按当前值拼出的查询匹配不上，改用轮询设备像素比。
			var last = window.devicePixelRatio;
			setInterval(function () {
				if (window.devicePixelRatio !== last) {
					last = window.devicePixelRatio;
					repaintPage();
				}
			}, 500);
			return;
		}
		var onChange = function () {
			query.removeEventListener('change', onChange);
			repaintPage();
			watchScale();
		};
		query.addEventListener('change', onChange);
	};
	watchScale();
}
`
}
