"use strict";
var __createBinding = (this && this.__createBinding) || (Object.create ? (function(o, m, k, k2) {
    if (k2 === undefined) k2 = k;
    var desc = Object.getOwnPropertyDescriptor(m, k);
    if (!desc || ("get" in desc ? !m.__esModule : desc.writable || desc.configurable)) {
      desc = { enumerable: true, get: function() { return m[k]; } };
    }
    Object.defineProperty(o, k2, desc);
}) : (function(o, m, k, k2) {
    if (k2 === undefined) k2 = k;
    o[k2] = m[k];
}));
var __setModuleDefault = (this && this.__setModuleDefault) || (Object.create ? (function(o, v) {
    Object.defineProperty(o, "default", { enumerable: true, value: v });
}) : function(o, v) {
    o["default"] = v;
});
var __importStar = (this && this.__importStar) || (function () {
    var ownKeys = function(o) {
        ownKeys = Object.getOwnPropertyNames || function (o) {
            var ar = [];
            for (var k in o) if (Object.prototype.hasOwnProperty.call(o, k)) ar[ar.length] = k;
            return ar;
        };
        return ownKeys(o);
    };
    return function (mod) {
        if (mod && mod.__esModule) return mod;
        var result = {};
        if (mod != null) for (var k = ownKeys(mod), i = 0; i < k.length; i++) if (k[i] !== "default") __createBinding(result, mod, k[i]);
        __setModuleDefault(result, mod);
        return result;
    };
})();
Object.defineProperty(exports, "__esModule", { value: true });
exports.activateLSPClient = activateLSPClient;
exports.deactivateLSPClient = deactivateLSPClient;
exports.getLSPClient = getLSPClient;
const vscode = __importStar(require("vscode"));
const path = __importStar(require("path"));
const fs = __importStar(require("fs"));
const os = __importStar(require("os"));
const child_process_1 = require("child_process");
const util_1 = require("util");
const node_1 = require("vscode-languageclient/node");
let client = null;
const execFileAsync = (0, util_1.promisify)(child_process_1.execFile);
async function activateLSPClient(context) {
    // Guard against double initialization (can happen with multiple activation events)
    if (client) {
        console.log('Dingo LSP client already running, skipping duplicate activation');
        return;
    }
    const config = vscode.workspace.getConfiguration('dingo');
    // Check if LSP is enabled (could add opt-out setting later)
    const configuredLSPPath = config.get('lsp.path', 'dingo-lsp');
    const logLevel = config.get('lsp.logLevel', 'info');
    const transpileOnSave = config.get('transpileOnSave', true);
    const initialWorkspaceTranspile = config.get('lsp.initialWorkspaceTranspile', true);
    const sqliteLogging = config.get('lsp.sqliteLogging', false);
    const sqliteLogPath = config.get('lsp.sqliteLogPath', '');
    const offerToolInstallation = config.get('lsp.offerToolInstallation', true);
    const lspPath = await resolveLSPCommand(context, configuredLSPPath, offerToolInstallation);
    if (!lspPath) {
        return;
    }
    if (!(await ensureGoplsAvailable(offerToolInstallation))) {
        return;
    }
    // Build environment variables
    const env = {
        ...process.env,
        PATH: pathWithGoBin(process.env.PATH || ''),
        DINGO_LSP_LOG: logLevel,
        DINGO_AUTO_TRANSPILE: transpileOnSave.toString(),
        DINGO_INITIAL_WORKSPACE_TRANSPILE: initialWorkspaceTranspile.toString(),
    };
    // Add SQLite logging path if enabled
    if (sqliteLogging) {
        // Use provided path or default to temp directory
        const os = require('os');
        const dbPath = sqliteLogPath || path.join(os.tmpdir(), 'dingo-lsp.db');
        env.DINGO_LSP_SQLITE = dbPath;
        console.log(`Dingo LSP SQLite logging to: ${dbPath}`);
    }
    // Server options - start dingo-lsp binary
    const serverOptions = {
        command: lspPath,
        args: [],
        transport: node_1.TransportKind.stdio,
        options: { env }
    };
    // Client options - document selector and synchronization
    const clientOptions = {
        documentSelector: [
            { scheme: 'file', language: 'dingo' }
        ],
        synchronize: {
            // Notify server of Dingo source and binary source-map changes
            fileEvents: vscode.workspace.createFileSystemWatcher('**/*.{dingo,dmap}')
        },
        outputChannelName: 'Dingo Language Server',
        // Show error notifications and restart on errors
        errorHandler: {
            error: () => ({ action: 1 }), // Restart on error (was: 2 Continue)
            closed: () => ({ action: 1 }) // Restart on close
        },
        // Handle initialization failures
        initializationFailedHandler: (error) => {
            vscode.window.showErrorMessage(`Dingo LSP initialization failed: ${error.message}`, 'View Output').then(selection => {
                if (selection === 'View Output') {
                    client?.outputChannel.show();
                }
            });
            return false; // Don't retry immediately
        },
        // Middleware to deduplicate results (prevents duplicates from multiple providers)
        middleware: {
            provideHover: (document, position, token, next) => {
                const requestId = `${Date.now()}-${Math.random().toString(36).substr(2, 9)}`;
                console.log(`[Dingo Hover ${requestId}] START: ${document.uri.toString()}:${position.line}:${position.character}`);
                return Promise.resolve(next(document, position, token)).then(result => {
                    console.log(`[Dingo Hover ${requestId}] RESULT: ${result ? 'present' : 'null'}`);
                    if (result && result.contents) {
                        const contents = result.contents;
                        console.log(`[Dingo Hover ${requestId}] Content type: ${typeof contents}, kind: ${contents.kind || 'N/A'}`);
                        if (contents.value) {
                            console.log(`[Dingo Hover ${requestId}] Content preview: ${contents.value.substring(0, 100)}...`);
                        }
                    }
                    return result;
                });
            },
            provideDefinition: (document, position, token, next) => {
                return Promise.resolve(next(document, position, token)).then(result => {
                    if (!result || !Array.isArray(result)) {
                        return result;
                    }
                    // Deduplicate locations by URI + range
                    const seen = new Set();
                    const filtered = result.filter((loc) => {
                        const uri = loc.uri?.toString() || loc.targetUri?.toString() || '';
                        const range = loc.range || loc.targetRange;
                        const key = `${uri}:${range?.start?.line}:${range?.start?.character}`;
                        if (seen.has(key)) {
                            console.log('Dingo definition middleware: filtered duplicate', key);
                            return false;
                        }
                        seen.add(key);
                        return true;
                    });
                    console.log(`Dingo definition middleware: ${result.length} -> ${filtered.length} results`);
                    return filtered;
                });
            }
        }
    };
    // Create and start the language client
    client = new node_1.LanguageClient('dingo-lsp', 'Dingo Language Server', serverOptions, clientOptions);
    try {
        await client.start();
        console.log('Dingo LSP client started successfully');
        // Show notification if gopls is not installed
        client.onNotification('window/showMessage', (params) => {
            if (params.message.includes('gopls not found')) {
                vscode.window.showErrorMessage(params.message, 'Install gopls').then(selection => {
                    if (selection === 'Install gopls') {
                        vscode.env.openExternal(vscode.Uri.parse('https://github.com/golang/tools/tree/master/gopls#installation'));
                    }
                });
            }
        });
    }
    catch (error) {
        console.error('Failed to start Dingo LSP client:', error);
        // Show helpful error message
        if (error.message.includes('ENOENT') || error.message.includes('not found')) {
            vscode.window.showErrorMessage('dingo-lsp binary not found. Please ensure dingo is installed and dingo-lsp is in your PATH.', 'Install Dingo').then(selection => {
                if (selection === 'Install Dingo') {
                    vscode.env.openExternal(vscode.Uri.parse('https://dingolang.com/docs/installation'));
                }
            });
        }
        else {
            vscode.window.showErrorMessage(`Failed to start Dingo LSP: ${error.message}`);
        }
    }
    // Register commands only if not already registered (prevents double-registration errors)
    const commands = await vscode.commands.getCommands(true);
    if (!commands.includes('dingo.transpileCurrentFile')) {
        context.subscriptions.push(vscode.commands.registerCommand('dingo.transpileCurrentFile', async () => {
            const editor = vscode.window.activeTextEditor;
            if (!editor || editor.document.languageId !== 'dingo') {
                vscode.window.showErrorMessage('Not a Dingo file');
                return;
            }
            const filePath = editor.document.uri.fsPath;
            const terminal = vscode.window.createTerminal('Dingo Transpile');
            terminal.sendText(`dingo build ${filePath}`);
            terminal.show();
        }));
    }
    if (!commands.includes('dingo.transpileWorkspace')) {
        context.subscriptions.push(vscode.commands.registerCommand('dingo.transpileWorkspace', async () => {
            const terminal = vscode.window.createTerminal('Dingo Transpile');
            terminal.sendText('dingo build ./...');
            terminal.show();
        }));
    }
    if (!commands.includes('dingo.restartLSP')) {
        context.subscriptions.push(vscode.commands.registerCommand('dingo.restartLSP', async () => {
            if (client) {
                await client.stop();
                await client.start();
                vscode.window.showInformationMessage('Dingo LSP restarted');
            }
            else {
                vscode.window.showWarningMessage('Dingo LSP is not running');
            }
        }));
    }
}
async function deactivateLSPClient() {
    if (client) {
        await client.stop();
        client = null;
    }
}
function getLSPClient() {
    return client;
}
async function resolveLSPCommand(context, configuredPath, offerToolInstallation) {
    const explicitPath = configuredPath !== 'dingo-lsp' || hasPathSeparator(configuredPath);
    const configuredExecutable = await findExecutable(configuredPath);
    if (configuredExecutable) {
        return configuredExecutable;
    }
    if (explicitPath) {
        vscode.window.showErrorMessage(`Configured dingo-lsp binary was not found or is not executable: ${configuredPath}`);
        return null;
    }
    const bundled = await findBundledLSP(context);
    if (bundled) {
        return bundled;
    }
    const installed = offerToolInstallation
        ? await offerGoToolInstall('dingo-lsp', 'github.com/MadAppGang/dingo/cmd/dingo-lsp@latest', 'https://dingolang.com/docs/installation')
        : null;
    if (installed) {
        return installed;
    }
    vscode.window.showErrorMessage('dingo-lsp binary not found. Install Dingo, add dingo-lsp to PATH, or set dingo.lsp.path.', 'Install Dingo').then(selection => {
        if (selection === 'Install Dingo') {
            vscode.env.openExternal(vscode.Uri.parse('https://dingolang.com/docs/installation'));
        }
    });
    return null;
}
async function ensureGoplsAvailable(offerToolInstallation) {
    if (await findExecutable('gopls')) {
        return true;
    }
    if (offerToolInstallation) {
        const installed = await offerGoToolInstall('gopls', 'golang.org/x/tools/gopls@latest', 'https://go.dev/gopls/');
        return !!installed;
    }
    vscode.window.showErrorMessage('gopls is required for Dingo LSP features but was not found in PATH.', 'Install gopls').then(selection => {
        if (selection === 'Install gopls') {
            vscode.env.openExternal(vscode.Uri.parse('https://go.dev/gopls/'));
        }
    });
    return false;
}
async function findBundledLSP(context) {
    const executableSuffix = process.platform === 'win32' ? '.exe' : '';
    const platformArchName = `dingo-lsp-${process.platform}-${process.arch}${executableSuffix}`;
    const candidates = [
        path.join(context.extensionPath, 'bin', platformArchName),
        path.join(context.extensionPath, 'bin', `dingo-lsp${executableSuffix}`)
    ];
    for (const candidate of candidates) {
        if (await isExecutable(candidate)) {
            return candidate;
        }
    }
    return null;
}
async function offerGoToolInstall(toolName, packagePath, docsURL) {
    const selection = await vscode.window.showErrorMessage(`${toolName} was not found. Install it with "go install ${packagePath}"?`, `Install ${toolName}`, 'Open docs');
    if (selection === 'Open docs') {
        vscode.env.openExternal(vscode.Uri.parse(docsURL));
        return null;
    }
    if (selection !== `Install ${toolName}`) {
        return null;
    }
    const goCommand = await findExecutable('go');
    if (!goCommand) {
        vscode.window.showErrorMessage(`Cannot install ${toolName}: Go was not found in PATH.`);
        return null;
    }
    try {
        await vscode.window.withProgress({
            location: vscode.ProgressLocation.Notification,
            title: `Installing ${toolName}`,
            cancellable: false
        }, async () => {
            await execFileAsync(goCommand, ['install', packagePath], {
                env: {
                    ...process.env,
                    PATH: pathWithGoBin(process.env.PATH || '')
                }
            });
        });
    }
    catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        vscode.window.showErrorMessage(`Failed to install ${toolName}: ${message}`);
        return null;
    }
    const installed = await findExecutable(toolName);
    if (!installed) {
        vscode.window.showWarningMessage(`${toolName} was installed, but its directory is not on PATH.`);
    }
    return installed;
}
async function findExecutable(command) {
    if (hasPathSeparator(command) || path.isAbsolute(command)) {
        return await isExecutable(command) ? command : null;
    }
    const searchPaths = pathWithGoBin(process.env.PATH || '').split(path.delimiter).filter(Boolean);
    const extensions = executableExtensions();
    for (const dir of searchPaths) {
        for (const ext of extensions) {
            const candidate = path.join(dir, command + ext);
            if (await isExecutable(candidate)) {
                return candidate;
            }
        }
    }
    return null;
}
async function isExecutable(filePath) {
    try {
        const mode = process.platform === 'win32' ? fs.constants.F_OK : fs.constants.X_OK;
        await fs.promises.access(filePath, mode);
        return true;
    }
    catch {
        return false;
    }
}
function pathWithGoBin(pathValue) {
    const parts = pathValue.split(path.delimiter).filter(Boolean);
    for (const goBin of goBinPaths()) {
        if (!parts.includes(goBin)) {
            parts.push(goBin);
        }
    }
    return parts.join(path.delimiter);
}
function goBinPaths() {
    const candidates = new Set();
    if (process.env.GOBIN) {
        candidates.add(process.env.GOBIN);
    }
    if (process.env.GOPATH) {
        for (const goPath of process.env.GOPATH.split(path.delimiter)) {
            if (goPath) {
                candidates.add(path.join(goPath, 'bin'));
            }
        }
    }
    candidates.add(path.join(os.homedir(), 'go', 'bin'));
    return Array.from(candidates);
}
function executableExtensions() {
    if (process.platform !== 'win32') {
        return [''];
    }
    const pathext = process.env.PATHEXT || '.EXE;.CMD;.BAT;.COM';
    return pathext.split(';').map(ext => ext.toLowerCase());
}
function hasPathSeparator(value) {
    return value.includes('/') || value.includes('\\');
}
//# sourceMappingURL=lspClient.js.map