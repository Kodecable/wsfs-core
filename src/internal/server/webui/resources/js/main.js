"use strict"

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
            "Connection failed": "连接失败",
            "Invalid name": "名称无效",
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
    root.querySelectorAll("[data-t]").forEach(I18nElement)
}

I18nTree(document)

class Dialog {
    constructor(title, icon, content, actions) {
        this.element = document.createElement("dialog")
        this.element.setAttribute("aria-labelledby", "dialog-title")
        this.element.innerHTML = `
            <form method="dialog" class="column">
                <h1 id="dialog-title"><span class="icon"></span><span></span></h1>
                ${content}
                <footer class="rrow">${actions}</footer>
            </form>`
        I18nTree(this.element)
        this.footer = this.element.querySelector("footer")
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
        const heading = this.element.querySelector("h1")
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
        dialog.querySelector("form").inert = true
        const transitions = dialog.getAnimations().filter(animation =>
            animation.transitionProperty === "opacity" || animation.transitionProperty === "transform")
        await Promise.allSettled(transitions.map(animation => animation.finished))
        dialog.close(value)
    }
}

async function inputDialog(title, icon, label, value) {
    const dialog = new Dialog(title, icon,
        `<label class="column"><span></span><input required autofocus></label>`,
        `<button value="confirm"><span class="icon confirmIcon"></span><span data-t>Create</span></button>
         <button value="cancel" formnovalidate><span class="icon closeIcon"></span><span data-t>Cancel</span></button>`)
    dialog.element.querySelector("label span").textContent = label
    const input = dialog.element.querySelector("input")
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
            `<button><span class="icon closeIcon"></span><span data-t>Close</span></button>`)
        this.footer.hidden = true
        this.description = this.element.querySelector("p")
        this.bar = this.element.querySelector("progress")
        this.bar.setAttribute("aria-label", title)
        this.percent = this.element.querySelector("output")
        this.eta = this.element.querySelector("section span")
        this.errors = this.element.querySelector(".errors")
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
        this.element.querySelector("section").remove()
        this.footer.hidden = false
        this.footer.querySelector("button").focus()
    }
}
