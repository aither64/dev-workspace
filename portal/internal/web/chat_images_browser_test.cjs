"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const {chromium, firefox, expect} = require("@playwright/test");
const baseURL = process.argv[2];
const source = name => `/artifact-previews/example/${name}.png?label=a%26b&v=1`;
const escape = text => text.replaceAll("&", "&amp;").replaceAll('"', "&quot;");
const entry = (itemId, kind, html) => ({itemId, kind, html, text: "Synthetic image fixture",
  turnId: "image-turn", turnStatus: "completed"});

(async () => {
  for (const engine of [chromium, firefox]) {
    const browser = await engine.launch({headless: true, ...(engine === chromium ? {channel: "chromium"} : {})});
    try {
      const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 1280, height: 900}});
      const errors = [];
      page.on("pageerror", error => errors.push(error.message));
      let revision = 0;
      const entries = () => [
        entry("wide", "userMessage", `<p>Wide image ${revision}<img alt="Wide landscape" src="${escape(source("wide"))}"></p>`),
        entry("tall", "agentMessage", `<ul><li><a href="/example/?linked=original"><img alt="Tall portrait" src="${escape(source("tall"))}"></a> <a href="/example/?text=original">Text link</a></li></ul>`),
        entry("small", "agentMessage", `<p><img alt="Small icon" src="${escape(source("small"))}"></p>`),
        entry("mixed", "agentMessage", `<p><a href="/example/?mixed=original" target="_blank" rel="noopener"><span>Linked caption</span> <img alt="Mixed landscape" src="${escape(source("wide"))}"></a></p>`),
        entry("multi", "agentMessage", `<p><a href="/example/?multi=original" target="_blank" rel="noopener"><img alt="First linked" src="${escape(source("wide"))}"><img alt="Second linked" src="${escape(source("small"))}"></a></p>`),
      ];
      await page.route(/\/(?:api\/sessions\/example|codex\/conversations\/example(?:~implementer0)?)\/.*/, async route => {
        const path = new URL(route.request().url()).pathname;
        const operation = path.split("/").at(-1);
        if (operation === "thread" || operation === "page") return route.fulfill({json: {
          threadId: path.includes("~implementer0") ? "member-thread" : "thread-1", status: "idle",
          latestTurnId: "image-turn", collaborationMode: "default", model: "model-1", reasoningEffort: "medium",
          entries: path.includes("~implementer0") ? [] : entries(), hasOlder: false,
        }});
        if (operation === "pending" || operation === "queue") return route.fulfill({json: []});
        if (operation === "details") return route.fulfill({json: {repositoriesHTML: "", artifactsHTML: "", readyMembers: ["implementer0"]}});
        return route.continue();
      });
      await page.goto(baseURL + "/example/#codex");
      const previews = page.locator("#transcript .message-image");
      const dialog = page.locator("#chat-image-dialog"), expanded = dialog.locator("img");
      // Select images by their retained alt text, independent of transcript keys.
      const trigger = alt => page.locator("#transcript .message-image-trigger").filter({has: page.getByAltText(alt, {exact: true})});
      await expect(previews).toHaveCount(6);
      await expect(trigger("Wide landscape")).toHaveAccessibleName("Expand image: Wide landscape");
      await expect.poll(() => page.locator("#transcript .message-image img").evaluateAll(images => images.every(image => image.complete && image.naturalWidth > 0))).toBe(true);
      const checkPreviews = async () => {
        const geometry = await page.locator("#transcript").evaluate(transcript => {
          const box = element => { const r = element.getBoundingClientRect(); return {x:r.x, right:r.right, width:r.width, height:r.height}; };
          return {width: innerWidth, height: innerHeight, documentWidth: document.documentElement.scrollWidth,
            transcriptWidth: transcript.clientWidth, transcriptScrollWidth: transcript.scrollWidth,
            images: [...transcript.querySelectorAll(".message-image img")].map(image => ({...box(image), alt:image.alt,
              naturalWidth:image.naturalWidth, naturalHeight:image.naturalHeight, message:box(image.closest(".message"))}))};
        });
        assert(geometry.documentWidth <= geometry.width + 1, JSON.stringify(geometry));
        assert(geometry.transcriptScrollWidth <= geometry.transcriptWidth + 1, JSON.stringify(geometry));
        for (const image of geometry.images) {
          assert(image.x >= image.message.x && image.right <= image.message.right + 1, JSON.stringify(image));
          assert(image.height <= Math.min(384, geometry.height * .6) + 1, JSON.stringify(image));
          assert(Math.abs(image.width / image.height - image.naturalWidth / image.naturalHeight) < .02, JSON.stringify(image));
          assert(image.width <= image.naturalWidth && image.height <= image.naturalHeight, JSON.stringify(image));
        }
        return geometry;
      };
      const checkDialog = async () => {
        await expect(dialog).toBeVisible();
        await expect.poll(() => expanded.evaluate(image => image.complete && image.naturalWidth > 0)).toBe(true);
        const geometry = await dialog.evaluate(element => {
          const box = node => { const r = node.getBoundingClientRect(); return {x:r.x, y:r.y, right:r.right, bottom:r.bottom, width:r.width, height:r.height}; };
          const image = element.querySelector("img");
          return {viewport:{width:innerWidth,height:innerHeight}, dialog:box(element), image:box(image),
            ratio:image.naturalWidth/image.naturalHeight, controls:[...element.querySelectorAll("a,button")].map(box)};
        });
        for (const box of [geometry.dialog, geometry.image, ...geometry.controls]) {
          assert(box.x >= 0 && box.y >= 0 && box.right <= geometry.viewport.width + 1 && box.bottom <= geometry.viewport.height + 1, JSON.stringify(geometry));
        }
        assert(Math.abs(geometry.image.width / geometry.image.height - geometry.ratio) < .02, JSON.stringify(geometry));
        return geometry;
      };
      const desktop = await checkPreviews();
      const unreadBefore = await page.locator("#new-output").isVisible();
      await trigger("Wide landscape").click();
      const large = await checkDialog();
      assert(large.image.width > desktop.images.find(image => image.alt === "Wide landscape").width, "viewer should offer more space than chat");
      await expect(expanded).toHaveAttribute("alt", "Wide landscape");
      await expect(dialog.getByRole("button", {name: "Close image viewer"})).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(dialog).not.toBeVisible();
      await expect(trigger("Wide landscape")).toBeFocused();
      assert.equal(await page.locator("#new-output").isVisible(), unreadBefore, "opening/closing an image changed unread output");
      await page.keyboard.press("Enter");
      await expect(dialog).toBeVisible();
      const download = dialog.getByRole("link", {name: "Download image", exact: true});
      const original = dialog.getByRole("link", {name: "Open original image in new tab", exact: true});
      await expect(download).toHaveAttribute("href", source("wide"));
      await expect(original).toHaveAttribute("href", source("wide"));
      await expect(original).toHaveAttribute("rel", "noopener noreferrer");
      const expectedBytes = await (await page.request.get(baseURL + source("wide"))).body();
      const [saved] = await Promise.all([page.waitForEvent("download"), download.click()]);
      assert.deepEqual(await fs.readFile(await saved.path()), expectedBytes, "download changed original bytes");
      const [raw] = await Promise.all([page.context().waitForEvent("page"), original.click()]);
      await raw.waitForLoadState();
      assert.equal(raw.url(), baseURL + source("wide"));
      assert.equal(await raw.evaluate(() => window.opener), null);
      await raw.close();
      await dialog.getByRole("button", {name: "Close image viewer"}).click();
      await expect(trigger("Wide landscape")).toBeFocused();
      // Linked images retain their ordinary modified-click destination.
      await expect(trigger("Tall portrait")).toHaveAttribute("href", "/example/?linked=original");
      await expect(page.getByRole("link", {name: "Text link", exact: true})).toHaveAttribute("href", "/example/?text=original");
      assert.equal(await page.locator("#transcript a a, #transcript button a, #transcript button button").count(), 0);
      const [linked] = await Promise.all([page.context().waitForEvent("page"), trigger("Tall portrait").click({modifiers:["Control"]})]);
      await linked.waitForLoadState();
      assert.equal(linked.url(), baseURL + "/example/?linked=original");
      await linked.close();
      await trigger("Tall portrait").focus();
      await page.keyboard.press("Space");
      await checkDialog();
      await expect(expanded).toHaveAttribute("alt", "Tall portrait");
      await expect(dialog.getByRole("link", {name: "Download image", exact: true})).toHaveAttribute("href", source("tall"));
      await page.keyboard.press("Escape");
      await expect(trigger("Tall portrait")).toBeFocused();
      // Text and multi-image anchors retain navigation and get per-image actions.
      const mixed = page.locator('a[href="/example/?mixed=original"]');
      const multi = page.locator('a[href="/example/?multi=original"]');
      await expect(mixed).toHaveAccessibleName("Linked caption Mixed landscape");
      assert.equal(await mixed.getAttribute("role"), null);
      assert.equal(await multi.getAttribute("role"), null);
      assert.equal(await page.locator("#transcript a button, #transcript a a").count(), 0);
      for (const [anchor, expectedURL, clickText] of [[mixed, "/example/?mixed=original", true], [multi, "/example/?multi=original", false]]) {
        const tab = page.context().waitForEvent("page");
        if (clickText) await anchor.getByText("Linked caption", {exact:true}).click();
        else { await anchor.focus(); await page.keyboard.press("Enter"); }
        const destination = await tab;
        await destination.waitForLoadState();
        assert.equal(destination.url(), baseURL + expectedURL);
        await destination.close();
      }
      await page.getByAltText("Mixed landscape", {exact:true}).click();
      await checkDialog();
      await expect(expanded).toHaveAttribute("alt", "Mixed landscape");
      await page.keyboard.press("Escape");
      for (const [alt, name] of [["Mixed landscape","wide"], ["First linked","wide"], ["Second linked","small"]]) {
        const actions = page.locator("#transcript").getByRole("group", {name:alt,exact:true});
        assert.equal(await actions.evaluate(element => element.closest("a") !== null), false);
        await expect(actions.getByRole("link", {name:"Download image",exact:true})).toHaveAttribute("href", source(name));
        await expect(actions.getByRole("link", {name:"Open original image in new tab",exact:true})).toHaveAttribute("href", source(name));
        await page.getByAltText(alt, {exact:true}).click();
        await expect(expanded).toHaveAttribute("alt", alt);
        await page.keyboard.press("Escape");
        const expand = actions.getByRole("button", {name:`Expand image: ${alt}`,exact:true});
        await expand.focus(); await page.keyboard.press("Enter");
        await checkDialog();
        await expect(expanded).toHaveAttribute("src", source(name));
        await expect(expanded).toHaveAttribute("alt", alt);
        await page.keyboard.press("Escape");
        await expect(expand).toBeFocused();
      }
      for (const viewport of [{width:375,height:720}, {width:375,height:320}]) {
        await page.setViewportSize(viewport);
        await checkPreviews();
        await trigger("Tall portrait").click();
        await checkDialog();
        await dialog.getByRole("button", {name: "Close image viewer"}).click();
      }
      await trigger("Small icon").focus();
      await page.keyboard.press("Space");
      await checkDialog();
      await expect(expanded).toHaveAttribute("alt", "Small icon");
      await page.keyboard.press("Escape");
      await expect(trigger("Small icon")).toBeFocused();
      revision++;
      await page.evaluate(() => fetch("/fixture/refresh"));
      await expect(page.locator("#transcript")).toContainText("Wide image 1");
      await page.locator('[data-transcript-filter="all"]').click();
      await page.locator('[data-transcript-filter="messages"]').click();
      await expect(previews).toHaveCount(6);
      await expect(page.locator("#transcript .message-image-actions")).toHaveCount(6);
      await expect(page.locator("#chat-image-dialog")).toHaveCount(1);
      await trigger("Wide landscape").click();
      // Inspect the synchronous reset before navigation replaces the document.
      const reset = await page.evaluate(() => {
        const selector = document.getElementById("codex-member");
        selector.value = "implementer0"; selector.dispatchEvent(new Event("change"));
        const viewer = document.getElementById("chat-image-dialog");
        return {open: viewer.open, source: viewer.querySelector("img").getAttribute("src")};
      });
      assert.deepEqual(reset, {open:false,source:null});
      await page.waitForURL("**/example/?member=implementer0#codex");
      await expect(dialog).not.toBeVisible();
      await expect(page.locator("#transcript .message-image")).toHaveCount(0);
      assert.deepEqual(errors, []);
      console.log(engine.name() + ": contained desktop/mobile/short previews, dialog geometry, keyboard/focus, original bytes/tab, image-only/mixed/multi-image links, rerender and member reset passed");
    } finally { await browser.close(); }
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
