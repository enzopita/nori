<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/banner/nori-banner-dark.svg">
    <img src="brand/banner/nori-banner-light.svg" width="100%" alt="Nori. Estabilidade em movimento.">
  </picture>
</p>

<p align="center"><a href="README.md">English</a> · <strong>Português (Brasil)</strong></p>

O Nori está sendo feito para você rodar e cuidar dos seus apps em um lugar só, tenha uma ou várias máquinas Linux. Quando cada app fica em uma máquina diferente, você acaba entrando em cada uma só para descobrir o que está rodando. As plataformas que resolvem isso podem exigir acesso root em todas as máquinas, consumir boa parte da memória das menores e não deixar claro quem fez cada mudança.

Hoje, você usa o Nori pela linha de comando. Ele cria apps a partir de imagens, guarda os dados e as senhas deles e também altera, inicia, para e remove cada um, em qualquer uma das suas máquinas. Ainda não tem interface web nem coloca apps na internet: cada app só responde na própria máquina, e o Nori mostra o comando para você abrir o app no seu computador.

## O que já funciona

Crie um app a partir de uma imagem com um comando, na máquina que você escolher. O Nori baixa a imagem, inicia o app e avisa se ele continua rodando. Você vê o estado dos seus apps em todas as máquinas. Eles voltam sozinhos quando falham ou quando uma máquina reinicia, mesmo com o Nori parado. Os que você parou continuam parados até você iniciar de novo. Os dados dos apps ficam em volumes, e um banco de dados ganha o seu mesmo que você não tenha pedido. Os apps de um mesmo projeto na mesma máquina se encontram pelo nome, e os de outro projeto não conseguem acessá-los.

Altere um app sem medo. O Nori baixa a nova imagem antes de parar qualquer coisa e, se a nova versão não ficar pronta, volta sozinho para a anterior. Um app pode ter uma verificação de saúde, que diz se ele está mesmo funcionando, ou ser um job, como a migração de um banco de dados, que roda uma vez e nunca se repete sozinho. Quando duas pessoas alteram o mesmo app, uma não sobrescreve o que a outra fez. Cada alteração fica guardada como uma revisão, com quem a fez e o que mudou, e um comando leva o app de volta a uma anterior. Se alguém mexer em um app direto na máquina dele, o Nori mostra o que está diferente e só desfaz quando você pedir. Você também lê o que seus apps escrevem sem precisar entrar nas máquinas. Quando um projeto não for mais necessário, um só comando remove tudo dele em todas as máquinas e pergunta à parte sobre os dados.

Guarde senhas e chaves como segredos. O servidor criptografa cada um, só os apps do mesmo projeto podem usar, e nenhum comando mostra o valor de novo. Quando uma senha muda, um comando entrega a nova a todos os apps que usam. Um projeto também pode ter a senha de um registry privado, para os apps dele rodarem imagens que não são públicas.

Traga um projeto que você já tem em um arquivo do Docker Compose. O Nori mostra o que criaria antes de qualquer coisa existir: os apps, o que muda em relação ao Docker e tudo o que precisa ser corrigido antes. Se você concordar, ele cria exatamente aquilo em uma máquina e inicia cada app depois dos que ele precisa. Todas as imagens são baixadas primeiro, então, se uma falhar, não sobra nada pela metade. Os dados que você tem no Docker continuam lá.

Veja todas as máquinas, quais estão online e quando as outras foram vistas pela última vez. O Nori mostra os containers que rodam no usuário dele em todas elas, inclusive os que estão parados. Os que rodam como root ou em outros usuários não aparecem. Se uma máquina não voltar mais, o Nori pode esquecê-la, e seus projetos seguem sem ela. Cada pessoa ou ferramenta pode ter um acesso próprio, só com as permissões necessárias, e você pode revogar esse acesso quando quiser. O log de auditoria mostra quem fez o quê e quando, inclusive ações que o Nori barrou. Não dá para editar nem apagar esse log pelo Nori.

Agentes de IA também podem usar o Nori. Ele gera instruções que sempre combinam com a sua versão e que mandam o agente olhar antes de mudar alguma coisa e perguntar a você antes de apagar qualquer coisa. O que ele consegue fazer de verdade depende do acesso que você der.

## O que muda na prática

Para adicionar uma máquina, basta um comando. Ela não abre nenhuma porta e se reconecta sozinha quando a rede cai e volta. Se algo não estiver pronto, o Nori explica o problema, por que ele importa e qual comando resolve.

A preparação da máquina usa root uma vez. O script mostra cada mudança e pede sua autorização antes de aplicar. Depois, o Nori roda como um usuário comum, então uma falha nele não entrega a máquina inteira. Os containers que ele não gerencia continuam do jeito que estão, desde que nenhum tenha um nome que o Nori reserva para os apps dele, `nori-app-<id>`. Tanto eles quanto os seus apps seguem no ar mesmo se o Nori parar ou receber uma atualização.

O Nori foi pensado para deixar a memória livre para os apps, e os testes do projeto falham quando ele consome mais do que o planejado. Você escolhe onde cada app roda. O Nori não monta um cluster nem muda apps de máquina por conta própria.

## Roteiro

Uma caixa marcada é algo que o Nori já faz hoje, com um teste que comprova. As fases vêm nesta ordem. As que ainda não começaram são só uma direção e podem mudar.

### Fase 0: Esqueleto (pronta)

- [x] Preparar a máquina uma vez com root e, daí em diante, rodar sem root
- [x] Conferir se uma máquina está pronta e ver qual comando resolve o que falta
- [x] Adicionar uma máquina com um comando, sem abrir nenhuma porta nela
- [x] Ver todas as máquinas, e os containers de todas elas, em um lugar só
- [x] Dar a cada pessoa ou ferramenta um acesso próprio e revogar quando quiser
- [x] Ver quem fez o quê e quando, inclusive o que foi barrado

### Fase 1: Gerenciar apps (em andamento)

- [x] Criar um app a partir de uma imagem e iniciar, parar, reiniciar e remover
- [x] Trazer os apps de volta depois de uma falha ou de a máquina reiniciar
- [x] Dar a um app as configurações, os arquivos e os limites de memória e processador dele
- [x] Guardar os dados dos apps em volumes
- [x] Guardar senhas e chaves criptografadas, como segredos que os apps usam pelo nome
- [x] Trocar um segredo de uma vez em todos os apps que usam
- [x] Usar imagens de um registry privado
- [x] Verificar a saúde de um app e voltar sozinho quando uma alteração não funciona
- [x] Ver cada alteração que um app teve e voltar a uma anterior
- [x] Iniciar um app só depois dos que ele precisa, como o banco de dados
- [x] Rodar um job uma vez, como a migração de um banco de dados
- [x] Ler e acompanhar o que um app escreve
- [x] Abrir um app no seu computador, por SSH
- [x] Impedir que os apps de um projeto acessem os de outro
- [x] Dar a alguém acesso a só alguns projetos
- [x] Ver o que alguém mudou à mão em uma máquina e desfazer quando você pedir
- [x] Remover um projeto de todas as máquinas, com tudo o que ele tem
- [x] Esquecer uma máquina que não volta mais
- [x] Ver o que um arquivo do Docker Compose criaria
- [x] Criar um projeto a partir de um arquivo do Docker Compose
- [x] Ensinar um agente de IA a usar o Nori
- [ ] Fazer tudo isso em uma interface web

### Fase 2: Publicar

- [ ] Abrir um app para a internet no seu próprio domínio
- [ ] Obter e renovar os certificados HTTPS automaticamente
- [ ] Atualizar um app sem tirá-lo do ar
- [ ] Abrir e fechar uma porta que não é de site, como a de um banco de dados, sem reiniciar o app

### Fase 3: GitOps e builds

- [ ] Fazer deploy de um app a partir de um repositório Git, que descreve o app em um arquivo
- [ ] Perceber uma nova versão no repositório e voltar a uma anterior
- [ ] Criar a imagem de um app a partir do Dockerfile dele, na máquina que você escolher
- [ ] Criar imagens para ARM e para x86 em qualquer um dos dois tipos de máquina

### Fase 4: Backup

- [ ] Fazer backup do servidor e restaurar
- [ ] Fazer backup dos dados dos apps e restaurar
- [ ] Trazer para o Nori os dados de um volume do Docker

### Fase 5: MCP

- [ ] Conectar um agente de IA direto ao Nori por MCP, um padrão de ferramentas para agentes de IA, dentro do acesso que você der

## Saiba mais

A documentação abaixo está em inglês:

- [Guia](docs/guide.md) para configurar, usar e manter o Nori rodando.
- [Como contribuir](CONTRIBUTING.md) para compilar e testar.
- [Glossário](GLOSSARY.md)
- [Decisões de arquitetura](docs/adr), que explicam por que o Nori funciona assim.
- [Identidade visual](brand)
- [Licença](LICENSE): AGPL-3.0.
