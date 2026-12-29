"use strict"

function $(selector, root = document) {
    return root.querySelector(selector)
}

function $$(selector, root = document) {
    return root.querySelectorAll(selector)
}

const I18nText = (() => {
    const locales = {
        // Key should be a BCP47 lang tag
        // The first key of keys with the same "language" part will be a fallback
        "zh-Hans": {
            "Empty directory": "目录为空",
            "Name": "名称",
            "Size": "大小",
            "Modification Time": "修改时间",
            "Error(s) occurred": "发生错误",
            "New folder name:": "新文件夹名：",
            "Creating": "创建中",
            "Uploading": "上传中",
            "More than 1 day": "超过 1 天",
            "Upload": "上传文件",
            "Drop files to upload": "拖拽文件到此处上传",
            "New folder": "新建文件夹",
            "Return to root": "回到根目录",
            "Not found": "资源不存在",
            "Cancel": "取消",
            "Create": "创建",
            "Close": "关闭",
            "Upload failed": "上传失败",
            "Create folder failed": "创建文件夹失败",
            "Copy failed": "拷贝失败",
            "Delete failed": "删除失败",
            "Connection failed": "连接失败",
            "Invalid name": "名称无效",
            "Download": "下载",
            "Copy": "拷贝",
            "Copying": "正在拷贝",
            "Confirm": "确认",
            "Delete": "删除",
            "Deleting": "正在删除",
            "Delete this file?": "确定删除这个文件吗？",
            "Delete this folder and all its contents?": "确定删除这个文件夹及其全部内容吗？",
            "Name conflict": "名称冲突",
            "Already exists": "已存在同名项目",
            "Overwrite": "覆盖",
            "Rename": "重命名",
            "Skip": "跳过",
            "Always do this for this batch": "总是如此（仅限本次操作）",
            "Forbidden": "拒绝访问",
        },
    }
    const language = navigator.language.toLowerCase()
    const keys = Object.keys(locales)
    const lang = keys.find(key => key.toLowerCase() === language)
        ?? keys.find(key => key.split("-")[0] === language.split("-")[0])
    if (lang) document.documentElement.lang = lang
    const translations = Object.assign(Object.create(null), locales[lang])
    return text => translations[text] ?? text
})()

function I18nElement(element) {
    element.textContent = I18nText(element.textContent)
}

function I18nTree(root) {
    $$("[data-t]", root).forEach(I18nElement)
}

I18nTree(document)

function iconButton(label, icon, { download = false, ...options } = {}) {
    const button = document.createElement(download ? "a" : "button")
    button.className = "button"
    if (download) button.download = ""
    Object.assign(button, options)
    const symbol = document.createElement("span")
    symbol.className = "icon " + icon
    const text = document.createElement("span")
    text.textContent = I18nText(label)
    button.append(symbol, text)
    return button
}

class Dialog {
    static #nextId = 0

    constructor(title, icon, content, ...actions) {
        this.element = document.createElement("dialog")
        const titleId = "dialog-title-" + ++Dialog.#nextId
        this.element.setAttribute("aria-labelledby", titleId)
        this.element.innerHTML = `
            <form method="dialog" class="column">
                <h1 id="${titleId}"><span class="icon"></span><span></span></h1>
                ${content}
                <footer class="rrow"></footer>
            </form>`
        I18nTree(this.element)
        this.footer = $("footer", this.element)
        this.footer.append(...actions)
        this.element.addEventListener("submit", event => {
            event.preventDefault()
            this.close(event.submitter?.value)
        })
        this.element.addEventListener("cancel", event => {
            event.preventDefault()
            // A running transfer has no dismiss action.
            if (!this.footer.hidden) this.close()
        })
        this.setTitle(title, icon)
    }

    setTitle(title, icon) {
        const heading = $("h1", this.element)
        heading.firstElementChild.className = "icon " + icon
        heading.lastElementChild.textContent = title
    }

    open() {
        const dialog = this.element
        document.body.append(dialog)
        const closed = new Promise(resolve => {
            dialog.addEventListener("close", () => {
                dialog.remove()
                resolve(dialog.returnValue)
            }, { once: true })
        })
        try {
            dialog.showModal()
        } catch (error) {
            dialog.remove()
            throw error
        }
        return closed
    }

    async close(value = "") {
        const dialog = this.element
        if (!dialog.open || dialog.classList.contains("closing")) return
        // Keep the modal and its backdrop in the top layer until the fade ends.
        dialog.classList.add("closing")
        $("form", dialog).inert = true
        const transitions = dialog.getAnimations().filter(animation =>
            animation.transitionProperty === "opacity" || animation.transitionProperty === "transform")
        await Promise.allSettled(transitions.map(animation => animation.finished))
        dialog.close(value)
    }
}

async function errorDialog(message) {
    const dialog = new Dialog(I18nText("Error(s) occurred"), "errorIcon", "<p></p>",
        iconButton("Close", "closeIcon"))
    $("p", dialog.element).textContent = message
    await dialog.open()
}

async function inputDialog(title, icon, label, value) {
    const dialog = new Dialog(title, icon,
        `<label class="column"><span></span><input required autofocus></label>`,
        iconButton("Create", "confirmIcon", { value: "confirm" }),
        iconButton("Cancel", "closeIcon", { value: "cancel", formNoValidate: true }))
    $("label span", dialog.element).textContent = label
    const input = $("input", dialog.element)
    input.value = value
    const closed = dialog.open()
    input.select()
    return await closed === "confirm" ? input.value : null
}

class ProgressDialog extends Dialog {
    constructor(title, icon) {
        super(title, icon,
            `<section class="column">
                <p class="description"></p>
                <progress></progress>
                <div class="row row-separation"><output></output><span></span></div>
            </section>
            <div class="errors" hidden></div>`,
            iconButton("Close", "closeIcon"))
        this.footer.hidden = true
        this.description = $("p", this.element)
        this.bar = $("progress", this.element)
        this.bar.setAttribute("aria-label", title)
        this.percent = $("output", this.element)
        this.eta = $("section span", this.element)
        this.errors = $(".errors", this.element)
    }

    update(name, fraction, eta = "") {
        this.description.textContent = name
        if (fraction !== undefined) {
            this.bar.value = fraction
            this.percent.textContent = Math.floor(fraction * 100) + "%"
        }
        this.eta.textContent = eta
    }

    error(message) {
        const line = document.createElement("p")
        line.textContent = message
        this.errors.append(line)
        this.errors.hidden = false
    }

    finish() {
        if (this.errors.hidden) {
            this.close()
            return
        }
        this.setTitle(I18nText("Error(s) occurred"), "errorIcon")
        $("section", this.element).remove()
        this.footer.hidden = false
        $("button", this.footer).focus()
    }
}
