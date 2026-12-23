<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/banner/nori-banner-dark.svg">
    <img src="brand/banner/nori-banner-light.svg" width="100%" alt="Nori. Estabilidade em movimento.">
  </picture>
</p>

<p align="center"><a href="README.md">English</a> · <strong>Português (Brasil)</strong></p>

O Nori está sendo feito para você rodar e cuidar dos seus apps em um lugar só, tenha uma ou várias máquinas Linux. Quando cada app fica em uma máquina diferente, você acaba entrando em cada uma só para descobrir o que está rodando. As plataformas que resolvem isso podem exigir acesso root em todas as máquinas, consumir boa parte da memória das menores e não deixar claro quem fez cada mudança.

O Nori já cria apps a partir de imagens, abre as portas deles na própria máquina e também altera, inicia, para e remove esses apps, mas ainda não dá armazenamento a eles nem guarda os segredos deles, e não tem interface web. Por enquanto, pela linha de comando, você acompanha as máquinas, os apps e containers delas, os acessos e as ações.

## O que já funciona

Crie um app a partir de uma imagem com um comando, na máquina que você escolher. O Nori baixa a imagem, inicia o app e avisa se ele continua rodando. Você vê o estado dos seus apps em todas as máquinas. Eles voltam sozinhos quando falham ou quando uma máquina reinicia, mesmo com o Nori parado. Os que você parou continuam parados até você iniciar de novo. Os dados dos apps ficam em volumes, e um banco de dados ganha o seu mesmo que você não tenha pedido. Os apps de um mesmo projeto se encontram pelo nome, e os de outro projeto não conseguem acessá-los.

Altere um app sem medo. O Nori baixa a nova imagem antes de parar qualquer coisa e, se a nova versão não ficar pronta, volta sozinho para a anterior. Um app pode ter uma verificação de saúde, que diz se ele está mesmo funcionando, ou ser um job, como a migração de um banco de dados, que roda uma vez e nunca se repete sozinho. Quando duas pessoas alteram o mesmo app, uma não sobrescreve o que a outra fez. Cada alteração fica guardada como uma revisão, com quem a fez e o que mudou, e um comando leva o app de volta a uma anterior. Se alguém mexer em um app direto na máquina dele, o Nori mostra o que está diferente e só desfaz quando você pedir. Você também lê o que seus apps escrevem sem precisar entrar nas máquinas. Quando um projeto não for mais necessário, um só comando remove tudo dele em todas as máquinas e pergunta à parte sobre os dados.

Traga um projeto que você já tem em um arquivo do Docker Compose. O Nori mostra o que criaria antes de qualquer coisa existir: os apps, o que muda em relação ao Docker e tudo o que precisa ser corrigido antes. Se você concordar, ele cria exatamente aquilo em uma máquina e inicia cada app depois dos que ele precisa. Todas as imagens são baixadas primeiro, então, se uma falhar, não sobra nada pela metade. Os dados que você tem no Docker continuam lá.

Veja todas as máquinas, quais estão online e quando as outras foram vistas pela última vez. O Nori mostra os containers que rodam no usuário dele em todas elas, inclusive os que estão parados. Os que rodam como root ou em outros usuários não aparecem. Cada pessoa ou ferramenta pode ter um acesso próprio, só com as permissões necessárias, e você pode revogar esse acesso quando quiser. O log de auditoria mostra quem fez o quê e quando, inclusive ações que o Nori barrou. Não dá para editar nem apagar esse log pelo Nori.

## O que muda na prática

Para adicionar uma máquina, basta um comando. Ela não abre nenhuma porta e se reconecta sozinha quando a rede cai e volta. Se algo não estiver pronto, o Nori explica o problema, por que ele importa e qual comando resolve.

A preparação da máquina usa root uma vez. O script mostra cada mudança e pede sua autorização antes de aplicar. Depois, o Nori roda como um usuário comum, então uma falha nele não entrega a máquina inteira. Os containers que ele não criou continuam do jeito que estão, e tanto eles quanto os seus apps seguem no ar mesmo se o Nori parar ou receber uma atualização.

O Nori foi pensado para deixar a memória livre para os apps, e os testes do projeto falham quando ele consome mais do que o planejado. Você escolhe onde cada app roda. O Nori não monta um cluster nem muda apps de máquina por conta própria.

## O que vem pela frente

O próximo passo é dar armazenamento e segredos aos apps, primeiro pela linha de comando e depois numa interface web. Depois vem publicar apps no seu domínio, com HTTPS automático e atualizações sem derrubar o que está no ar, fazer deploy direto de um repositório Git, criar backups e permitir que assistentes de IA usem o Nori dentro das permissões que você der.

## Saiba mais

A documentação abaixo está em inglês:

- [Guia](docs/guide.md) para configurar, usar e manter o Nori rodando.
- [Como contribuir](CONTRIBUTING.md) para compilar e testar.
- [Glossário](GLOSSARY.md)
- [Decisões de arquitetura](docs/adr), que explicam por que o Nori funciona assim.
- [Identidade visual](brand)
- [Licença](LICENSE): AGPL-3.0.
