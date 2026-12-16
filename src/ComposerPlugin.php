<?php

namespace Stubbedev\Laraveld;

use Composer\Composer;
use Composer\EventDispatcher\EventSubscriberInterface;
use Composer\IO\IOInterface;
use Composer\Plugin\PluginInterface;
use Composer\Script\Event;
use Composer\Script\ScriptEvents;

// On install/update of this package, fetch the right-arch native binary and wire
// it into the project's .mcp.json so the MCP client runs the binary directly.
// PHP is the installer, not the runtime — nothing wraps the binary's execution.
final class ComposerPlugin implements PluginInterface, EventSubscriberInterface
{
    private Composer $composer;
    private IOInterface $io;

    public function activate(Composer $composer, IOInterface $io): void
    {
        $this->composer = $composer;
        $this->io = $io;
    }

    public function deactivate(Composer $composer, IOInterface $io): void {}

    public function uninstall(Composer $composer, IOInterface $io): void {}

    public static function getSubscribedEvents(): array
    {
        return [
            ScriptEvents::POST_INSTALL_CMD => 'onComposerEvent',
            ScriptEvents::POST_UPDATE_CMD => 'onComposerEvent',
        ];
    }

    public function onComposerEvent(Event $event): void
    {
        if (getenv('LARAVELD_SKIP_DOWNLOAD') === '1') {
            return;
        }
        try {
            $bin = Binary::ensure();
        } catch (\Throwable $e) {
            $this->io->writeError("<warning>[laraveld] {$e->getMessage()}</warning>");
            $this->io->writeError("<warning>[laraveld] Re-run 'composer install' once online to fetch the binary.</warning>");
            return;
        }
        $this->writeMcpConfig($bin);
    }

    private function writeMcpConfig(string $bin): void
    {
        $vendorDir = (string) $this->composer->getConfig()->get('vendor-dir');
        $projectRoot = dirname($vendorDir);
        $configPath = $projectRoot . '/.mcp.json';

        // Relative path: the committed .mcp.json then resolves on every machine
        // that runs `composer install` (the binary lives in the vendor dir).
        $command = $this->relativePath($projectRoot, $bin);

        $data = [];
        if (is_file($configPath)) {
            $decoded = json_decode((string) file_get_contents($configPath), true);
            if (!is_array($decoded)) {
                $this->io->writeError("<warning>[laraveld] {$configPath} is not a JSON object; add {\"mcpServers\": {\"laraveld\": {\"command\": \"{$command}\"}}} yourself.</warning>");
                return;
            }
            $data = $decoded;
        }
        if (($data['mcpServers']['laraveld']['command'] ?? null) === $command) {
            return; // already configured — avoid rewriting the file
        }
        $data['mcpServers']['laraveld'] = ['command' => $command];

        file_put_contents(
            $configPath,
            json_encode($data, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES) . "\n"
        );
        $this->io->write("<info>[laraveld] Registered 'laraveld' in .mcp.json ({$command})</info>");
    }

    private function relativePath(string $base, string $path): string
    {
        $base = rtrim($base, '/') . '/';
        if (str_starts_with($path, $base)) {
            return substr($path, strlen($base));
        }
        return $path; // outside the project (e.g. a global install) — keep absolute
    }
}
